package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type NodeConfig struct {
	Hostname string
	IP       string
	RackID   string
	Model    string
	CPULimit float64
}

type fanState struct {
	ID    string  `json:"id"`
	RPM   float64 `json:"rpm"`
	Fault bool    `json:"fault"`
}

type psuState struct {
	ID    string  `json:"id"`
	Power float64 `json:"power_watts"`
	Fault bool    `json:"fault"`
}

type diskState struct {
	ID          string  `json:"id"`
	Temperature float64 `json:"temperature_celsius"`
	Wear        float64 `json:"wear"`
	MediaErrors uint64  `json:"media_errors"`
	Fault       bool    `json:"fault"`
	thermal     int
	wearWarning bool
}

type dimmState struct {
	ID            string `json:"id"`
	Correctable   uint64 `json:"correctable_errors"`
	Uncorrectable uint64 `json:"uncorrectable_errors"`
	Fault         bool   `json:"fault"`
}

type SimState struct {
	mu          sync.RWMutex
	CPUPercent  float64      `json:"cpu_percent"`
	WorkloadCPU float64      `json:"workload_cpu_percent"`
	MemUsed     float64      `json:"mem_used_bytes"`
	MemLimit    float64      `json:"mem_limit_bytes"`
	CPUTemp     float64      `json:"cpu_temp_celsius"`
	FanRPM      float64      `json:"fan_rpm"`
	PowerWatts  float64      `json:"power_watts"`
	PSUHealthy  float64      `json:"psu_healthy"`
	FanFault    bool         `json:"fan_fault"`
	PSUFault    bool         `json:"psu_fault"`
	AmbientTemp float64      `json:"ambient_temp_celsius"`
	Fans        [6]fanState  `json:"fans"`
	PSUs        [2]psuState  `json:"psus"`
	Disks       [2]diskState `json:"nvme"`
	DIMMs       [4]dimmState `json:"dimms"`
	cpuThermal  int
}

// --- Docker Unix Socket Client (Zero external dependencies) ---

type dockerContainer struct {
	ID string `json:"Id"`
}

type dockerStatsResp struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64 `json:"usage"`
	} `json:"memory_stats"`
}

type cpuSample struct {
	usageNano uint64
	ts        time.Time
}

type DockerAggregator struct {
	client   *http.Client
	nodeName string
	prev     map[string]cpuSample
}

func newDockerAggregator(nodeName string) *DockerAggregator {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return net.DialTimeout("unix", "/var/run/docker.sock", 2*time.Second)
		},
	}
	return &DockerAggregator{
		client:   &http.Client{Transport: tr, Timeout: 3 * time.Second},
		nodeName: nodeName,
		prev:     make(map[string]cpuSample),
	}
}

// Collect trả về tổng % CPU và tổng RAM (bytes) của tất cả workload container thuộc nodeName
func (d *DockerAggregator) Collect(cpuLimit float64) (totalCPUPct float64, totalMemBytes float64) {
	filterJSON := fmt.Sprintf(`{"label":["dcsim.node=%s"]}`, d.nodeName)
	listURL := "http://docker/containers/json?filters=" + url.QueryEscape(filterJSON)

	resp, err := d.client.Get(listURL)
	if err != nil {
		return 0, 0 // Không mount docker.sock hoặc lỗi -> fallback về 0
	}
	defer resp.Body.Close()

	var containers []dockerContainer
	if err := json.NewDecoder(resp.Body).Decode(&containers); err != nil {
		return 0, 0
	}

	activeIDs := make(map[string]bool, len(containers))
	now := time.Now()

	for _, c := range containers {
		activeIDs[c.ID] = true
		statsURL := fmt.Sprintf("http://docker/containers/%s/stats?stream=false&one-shot=true", c.ID)
		sResp, err := d.client.Get(statsURL)
		if err != nil {
			continue
		}
		var st dockerStatsResp
		err = json.NewDecoder(sResp.Body).Decode(&st)
		sResp.Body.Close()
		if err != nil {
			continue
		}

		totalMemBytes += float64(st.MemoryStats.Usage)

		currUsage := st.CPUStats.CPUUsage.TotalUsage
		if prevSample, ok := d.prev[c.ID]; ok && currUsage >= prevSample.usageNano {
			dt := now.Sub(prevSample.ts).Seconds()
			if dt > 0 {
				deltaNano := float64(currUsage - prevSample.usageNano)
				totalCPUPct += (deltaNano / (1e9 * dt * cpuLimit)) * 100.0
			}
		}
		d.prev[c.ID] = cpuSample{usageNano: currUsage, ts: now}
	}

	// Dọn cache các container đã dừng
	for id := range d.prev {
		if !activeIDs[id] {
			delete(d.prev, id)
		}
	}

	return totalCPUPct, totalMemBytes
}

// --- Cgroups v2 readers cho Base Host ---

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func readCgroupCPUUsageUsec() (uint64, error) {
	data, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "usage_usec ") {
			parts := strings.Fields(line)
			if len(parts) == 2 {
				return strconv.ParseUint(parts[1], 10, 64)
			}
		}
	}
	return 0, fmt.Errorf("usage_usec not found")
}

func readCgroupMemory() (used float64, limit float64) {
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.current"); err == nil {
		used, _ = strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	}
	if b, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		s := strings.TrimSpace(string(b))
		if s != "max" {
			limit, _ = strconv.ParseFloat(s, 64)
		}
	}
	if limit == 0 {
		limit = 512 * 1024 * 1024
	}
	return used, limit
}

type eventEmitter interface {
	emit(name, id, hwType string, severity int, body string)
}

type simMetrics struct {
	cpu, memUsed, memLimit                prometheus.Gauge
	temperature, fan, power, status, wear *prometheus.GaugeVec
	errors                                *prometheus.CounterVec
}

type simulator struct {
	state   *SimState
	metrics *simMetrics
	events  eventEmitter
}

func newSimulator(cfg NodeConfig, events eventEmitter) (*simulator, *prometheus.Registry) {
	state := &SimState{CPUTemp: 32, FanRPM: 2200, PowerWatts: 95, PSUHealthy: 1, AmbientTemp: 24}
	for i := range state.Fans {
		state.Fans[i] = fanState{ID: fmt.Sprintf("fan_%02d", i+1), RPM: 2200 * (0.975 + 0.01*float64(i))}
	}
	for i := range state.PSUs {
		state.PSUs[i] = psuState{ID: fmt.Sprintf("psu_%02d", i+1), Power: 47.5}
	}
	for i := range state.Disks {
		state.Disks[i] = diskState{ID: fmt.Sprintf("nvme_%02d", i+1), Temperature: 33, Wear: 0.08 + 0.04*float64(i)}
	}
	for i := range state.DIMMs {
		state.DIMMs[i].ID = fmt.Sprintf("dimm_%02d", i+1)
	}

	// Identity is attached by the collector's resource processor, not here.
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "hw_host_info", Help: "Static hardware metadata.",
		ConstLabels: prometheus.Labels{"model": cfg.Model, "os": "Ubuntu 24.04 LTS"},
	})
	info.Set(1)
	m := &simMetrics{
		cpu:         prometheus.NewGauge(prometheus.GaugeOpts{Name: "system_cpu_utilization", Help: "Node CPU utilization as a ratio."}),
		memUsed:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "system_memory_usage", Help: "Node memory usage in bytes.", ConstLabels: prometheus.Labels{"state": "used"}}),
		memLimit:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "system_memory_limit", Help: "Node memory limit in bytes."}),
		temperature: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hw_temperature", Help: "Hardware temperature in degrees Celsius."}, []string{"hw_id", "hw_type"}),
		fan:         prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hw_fan_speed", Help: "Fan speed in RPM."}, []string{"hw_id", "hw_type"}),
		power:       prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hw_power", Help: "Hardware power draw in watts."}, []string{"hw_id", "hw_type"}),
		status:      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hw_status", Help: "Hardware health, 1 for healthy and 0 for failed."}, []string{"hw_id", "hw_type"}),
		wear:        prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hw_physical_disk_wear", Help: "NVMe percentage used as a ratio."}, []string{"hw_id", "hw_type"}),
		errors:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hw_errors", Help: "Cumulative hardware errors."}, []string{"hw_id", "hw_type", "error_type"}),
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(info, m.cpu, m.memUsed, m.memLimit, m.temperature, m.fan, m.power, m.status, m.wear, m.errors)
	for _, disk := range state.Disks {
		m.errors.WithLabelValues(disk.ID, "physical_disk", "media")
	}
	for _, dimm := range state.DIMMs {
		m.errors.WithLabelValues(dimm.ID, "memory", "correctable")
		m.errors.WithLabelValues(dimm.ID, "memory", "uncorrectable")
	}
	sim := &simulator{state: state, metrics: m, events: events}
	_, state.MemLimit = readCgroupMemory()
	sim.publish()
	return sim, reg
}

// Caller holds state.mu when the simulator is serving requests.
func (s *simulator) publish() {
	st, m := s.state, s.metrics
	m.cpu.Set(st.CPUPercent / 100)
	m.memUsed.Set(st.MemUsed)
	m.memLimit.Set(st.MemLimit)
	m.temperature.WithLabelValues("cpu_01", "cpu").Set(st.CPUTemp)
	m.power.WithLabelValues("host", "host").Set(st.PowerWatts)
	for _, fan := range st.Fans {
		m.fan.WithLabelValues(fan.ID, "fan").Set(fan.RPM)
	}
	for _, psu := range st.PSUs {
		healthy := 1.0
		if psu.Fault {
			healthy = 0
		}
		m.status.WithLabelValues(psu.ID, "power_supply").Set(healthy)
		m.power.WithLabelValues(psu.ID, "power_supply").Set(psu.Power)
	}
	for _, disk := range st.Disks {
		m.temperature.WithLabelValues(disk.ID, "physical_disk").Set(disk.Temperature)
		m.wear.WithLabelValues(disk.ID, "physical_disk").Set(disk.Wear)
	}
}

// State 0 is normal, 1 warning and 2 critical. Recovery requires falling
// strictly below each threshold minus 5 degrees.
func thermalLevel(current int, temperature, warning, critical float64) int {
	if temperature >= critical {
		return 2
	}
	if current == 2 && temperature >= critical-5 {
		return 2
	}
	if temperature >= warning || (current > 0 && temperature >= warning-5) {
		return 1
	}
	return 0
}

func (s *simulator) updateThermals() {
	st := s.state
	level := thermalLevel(st.cpuThermal, st.CPUTemp, 80, 95)
	if level != st.cpuThermal {
		names := [...]string{"TemperatureNormal", "TemperatureAboveUpperNonCriticalThreshold", "TemperatureAboveUpperCriticalThreshold"}
		severity := [...]int{9, 13, 17}
		s.events.emit(names[level], "cpu_01", "cpu", severity[level], fmt.Sprintf("CPU temperature is %.1f C", st.CPUTemp))
		st.cpuThermal = level
	}
	for i := range st.Disks {
		disk := &st.Disks[i]
		level := thermalLevel(disk.thermal, disk.Temperature, 70, 80)
		if level != disk.thermal {
			names := [...]string{"NVMeTemperatureNormal", "NVMeTemperatureWarning", "NVMeTemperatureCritical"}
			severity := [...]int{9, 13, 17}
			s.events.emit(names[level], disk.ID, "physical_disk", severity[level], fmt.Sprintf("NVMe temperature is %.1f C", disk.Temperature))
			disk.thermal = level
		}
	}
}

func (s *simulator) sharePower() {
	st := s.state
	healthy := 0
	for _, psu := range st.PSUs {
		if !psu.Fault {
			healthy++
		}
	}
	for i := range st.PSUs {
		st.PSUs[i].Power = 0
		if !st.PSUs[i].Fault {
			st.PSUs[i].Power = st.PowerWatts / float64(healthy)
		}
	}
	st.PSUHealthy = 1
	if healthy < len(st.PSUs) {
		st.PSUHealthy = 0
	}
}

// step advances the coupled CPU, airflow and NVMe thermal model by dt seconds.
func (s *simulator) step(dt, cpuPercent, workloadCPU, memUsed, memLimit float64) {
	st := s.state
	st.mu.Lock()
	defer st.mu.Unlock()
	st.CPUPercent = math.Max(0, math.Min(100, cpuPercent))
	st.WorkloadCPU, st.MemUsed, st.MemLimit = workloadCPU, memUsed, memLimit

	failed := 0
	for _, fan := range st.Fans {
		if fan.Fault {
			failed++
		}
	}
	target := math.Min(7500, 2000+110*math.Max(0, st.CPUTemp-40)+float64(failed)*200)
	var airflow, fanPower float64
	for i := range st.Fans {
		fan := &st.Fans[i]
		fanTarget := target * (0.975 + 0.01*float64(i))
		down := 250.0
		if fan.Fault {
			fanTarget, down = 0, 800
		}
		fan.RPM += math.Max(-down*dt, math.Min(350*dt, fanTarget-fan.RPM))
		airflow += fan.RPM / float64(len(st.Fans))
		fanPower += 45.0 / float64(len(st.Fans)) * math.Pow(fan.RPM/7500, 3)
	}
	st.FanRPM = airflow
	cpuPower := (25 + 155*math.Pow(st.CPUPercent/100, 0.85)) * (1 + 0.015*math.Max(0, st.CPUTemp-40))
	resistance := 0.16 + (1.35-0.16)/(1+math.Pow(airflow/2200, 0.8))
	st.CPUTemp += dt / 95 * (cpuPower - (st.CPUTemp-st.AmbientTemp)/resistance)
	st.PowerWatts = 65 + cpuPower + fanPower
	s.sharePower()
	for i := range st.Disks {
		disk := &st.Disks[i]
		targetTemp := st.AmbientTemp + 7 + 0.25*math.Max(0, st.CPUTemp-st.AmbientTemp) + 3*st.CPUPercent/100
		disk.Temperature += (targetTemp - disk.Temperature) * (1 - math.Exp(-dt/60))
		disk.Wear = math.Min(1, disk.Wear+dt*(1e-9+4e-9*st.CPUPercent/100))
		if disk.Wear >= 0.8 && !disk.wearWarning {
			disk.wearWarning = true
			s.events.emit("NVMeWearWarning", disk.ID, "physical_disk", 13, fmt.Sprintf("NVMe percentage used is %.1f%%", disk.Wear*100))
		}
	}
	s.updateThermals()
	s.publish()
}

func (s *simulator) fault(action, target string) error {
	if action != "fan_fail" && action != "psu_fail" && action != "ecc_fail" && action != "disk_fail" && action != "reset" {
		return fmt.Errorf("use type=fan_fail, psu_fail, ecc_fail, disk_fail, or reset")
	}
	if target != "" && (action != "fan_fail" || target != "all") {
		return fmt.Errorf("target=all is supported only for fan_fail")
	}
	st := s.state
	st.mu.Lock()
	defer st.mu.Unlock()
	switch action {
	case "fan_fail":
		n := 1
		if target == "all" {
			n = len(st.Fans)
		}
		for i := range n {
			fan := &st.Fans[i]
			if !fan.Fault {
				fan.Fault = true
				s.events.emit("FanFailed", fan.ID, "fan", 17, "Fan failed")
			}
		}
		st.FanFault = true
	case "psu_fail":
		psu := &st.PSUs[0]
		if !psu.Fault {
			psu.Fault = true
			s.events.emit("PowerSupplyRedundancyLost", psu.ID, "power_supply", 13, "Power supply redundancy lost")
		}
		st.PSUFault = true
		s.sharePower()
	case "ecc_fail":
		dimm := &st.DIMMs[1]
		dimm.Correctable += 10
		dimm.Uncorrectable++
		s.metrics.errors.WithLabelValues(dimm.ID, "memory", "correctable").Add(10)
		s.metrics.errors.WithLabelValues(dimm.ID, "memory", "uncorrectable").Inc()
		if !dimm.Fault {
			dimm.Fault = true
			s.events.emit("MemoryECCPredictiveFailure", dimm.ID, "memory", 13, "Correctable ECC error burst")
			s.events.emit("MemoryECCUncorrectableError", dimm.ID, "memory", 21, "Uncorrectable ECC error")
		}
	case "disk_fail":
		disk := &st.Disks[0]
		disk.Temperature = math.Max(disk.Temperature, 76)
		disk.MediaErrors++
		s.metrics.errors.WithLabelValues(disk.ID, "physical_disk", "media").Inc()
		if !disk.Fault {
			disk.Fault = true
			s.events.emit("NVMeMediaErrorDetected", disk.ID, "physical_disk", 17, "NVMe media error detected")
		}
		s.updateThermals()
	case "reset":
		for i := range st.Fans {
			fan := &st.Fans[i]
			if fan.Fault {
				fan.Fault = false
				s.events.emit("FanRecovered", fan.ID, "fan", 9, "Fan recovered")
			}
		}
		for i := range st.PSUs {
			psu := &st.PSUs[i]
			if psu.Fault {
				psu.Fault = false
				s.events.emit("PowerSupplyRedundancyRestored", psu.ID, "power_supply", 9, "Power supply redundancy restored")
			}
		}
		for i := range st.DIMMs {
			dimm := &st.DIMMs[i]
			if dimm.Fault {
				dimm.Fault = false
				s.events.emit("MemoryECCNormal", dimm.ID, "memory", 9, "ECC fault cleared")
			}
		}
		for i := range st.Disks {
			disk := &st.Disks[i]
			if disk.Fault {
				disk.Fault = false
				s.events.emit("NVMeMediaErrorRecovered", disk.ID, "physical_disk", 9, "NVMe media fault cleared")
			}
		}
		st.FanFault, st.PSUFault = false, false
		s.sharePower()
	}
	s.publish()
	return nil
}

func main() {
	cpuLimit, _ := strconv.ParseFloat(getEnv("NODE_CPU_LIMIT", "2.0"), 64)
	if cpuLimit <= 0 || math.IsNaN(cpuLimit) || math.IsInf(cpuLimit, 0) {
		log.Fatal("NODE_CPU_LIMIT must be a positive finite number")
	}
	cfg := NodeConfig{
		Hostname: getEnv("NODE_HOSTNAME", "rack01-node01"),
		IP:       getEnv("NODE_IP", "10.10.1.11"),
		RackID:   getEnv("RACK_ID", "rack-01"),
		Model:    getEnv("NODE_MODEL", "Dell PowerEdge R750"),
		CPULimit: cpuLimit,
	}
	sim, reg := newSimulator(cfg, newSELEmitter())
	dockerAgg := newDockerAggregator(cfg.Hostname)
	go func() {
		prevCPU, prevErr := readCgroupCPUUsageUsec()
		prevTime := time.Now()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for range ticker.C {
			now := time.Now()
			dt := now.Sub(prevTime).Seconds()
			prevTime = now
			currCPU, err := readCgroupCPUUsageUsec()
			var baseCPU float64
			if err == nil && prevErr == nil && currCPU >= prevCPU {
				baseCPU = float64(currCPU-prevCPU) / (1e6 * dt * cfg.CPULimit) * 100
			}
			prevCPU, prevErr = currCPU, err
			workloadCPU, workloadMem := dockerAgg.Collect(cfg.CPULimit)
			baseMem, memLimit := readCgroupMemory()
			sim.step(dt, baseCPU+workloadCPU, workloadCPU, baseMem+workloadMem, memLimit)
		}
	}()
	http.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	http.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		sim.state.mu.RLock()
		defer sim.state.mu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"identity": cfg, "state": sim.state})
	})
	http.HandleFunc("/sim/fault", func(w http.ResponseWriter, r *http.Request) {
		action := r.URL.Query().Get("type")
		if err := sim.fault(action, r.URL.Query().Get("target")); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "Applied fault action: %s on %s\n", action, cfg.Hostname)
	})
	log.Printf("sim-daemon started for %s (%s) on :9100", cfg.Hostname, cfg.IP)
	log.Fatal(http.ListenAndServe(":9100", nil))
}
