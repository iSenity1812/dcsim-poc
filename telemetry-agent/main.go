package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kardianos/service"
	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	pb "github.com/open-telemetry/opamp-go/protobufs"
)

func env(key, fallback string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return fallback
}
func stateDir() string {
	if runtime.GOOS == "windows" {
		return env("STATE_DIR", filepath.Join(env("ProgramData", `C:\ProgramData`), "telemetry-agent"))
	}
	return env("STATE_DIR", "/var/lib/telemetry-agent")
}
func collector() string { return env("COLLECTOR_PATH", "otelcol-contrib") }

// atomicWrite keeps the last usable version if writing the replacement fails.
func atomicWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	// Windows cannot replace an existing file with os.Rename. The platform helper
	// uses ReplaceFile semantics there, and rename on Unix.
	return replaceFile(name, path)
}
func instanceID(dir string) (types.InstanceUid, error) {
	var id types.InstanceUid
	path := filepath.Join(dir, "instance-id")
	b, err := os.ReadFile(path)
	if err == nil {
		decoded, e := hex.DecodeString(strings.TrimSpace(string(b)))
		if e != nil || len(decoded) != len(id) {
			return id, errors.New("invalid persisted instance ID")
		}
		copy(id[:], decoded)
		return id, nil
	}
	if !os.IsNotExist(err) {
		return id, err
	}
	if _, err = rand.Read(id[:]); err != nil {
		return id, err
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id, atomicWrite(path, []byte(hex.EncodeToString(id[:])))
}
func kv(k, v string) *pb.KeyValue {
	return &pb.KeyValue{Key: k, Value: &pb.AnyValue{Value: &pb.AnyValue_StringValue{StringValue: v}}}
}
func hostIP() string {
	addresses, err := net.InterfaceAddrs()
	if err == nil {
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
	}
	return "127.0.0.1"
}

func hostKind() string {
	if mode := os.Getenv("AGENT_MODE"); mode != "" {
		return mode
	}
	if mode := os.Getenv("HOST_KIND"); mode != "" {
		return mode
	}
	for _, path := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(path); err == nil {
			return "simulated"
		}
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		s := string(data)
		if strings.Contains(s, "docker") || strings.Contains(s, "containerd") || strings.Contains(s, "kubepods") {
			return "simulated"
		}
	}
	if virtualMachine() {
		return "vm"
	}
	return "physical"
}

func description(id types.InstanceUid) *pb.AgentDescription {
	host, _ := os.Hostname()
	host = env("HOST_NAME", env("NODE_HOSTNAME", host))
	kind := hostKind()
	ident := []*pb.KeyValue{kv("host.name", host), kv("host.ip", env("HOST_IP", env("NODE_IP", hostIP()))), kv("dc.rack_id", env("DC_RACK_ID", env("RACK_ID", ""))), kv("host.kind", kind), kv("os.type", env("OS_TYPE", runtime.GOOS)), kv("service.instance.id", hex.EncodeToString(id[:]))}
	non := []*pb.KeyValue{kv("agent.capabilities", strings.Join(discover(kind), ","))}
	for _, x := range []struct{ key, name string }{{"LHM_URL", "agent.lhm_url"}, {"OTLP_GATEWAY_URL", "agent.otlp_gateway_url"}} {
		if v := os.Getenv(x.key); v != "" {
			non = append(non, kv(x.name, v))
		}
	}
	return &pb.AgentDescription{IdentifyingAttributes: ident, NonIdentifyingAttributes: non}
}
func probe(url, marker string) bool {
	c := http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := c.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return err == nil && (marker == "" || strings.Contains(string(b), marker))
}
func discover(kind string) []string {
	docker := false
	if kind == "simulated" && runtime.GOOS != "windows" {
		if c, err := net.DialTimeout("unix", "/var/run/docker.sock", time.Second); err == nil {
			c.Close()
			docker = true
		}
	}
	hwmon := false
	if kind != "simulated" && runtime.GOOS == "linux" {
		if entries, err := os.ReadDir("/sys/class/hwmon"); err == nil && len(entries) > 0 {
			hwmon = true
		}
	}
	return discoveredCapabilities(kind, runtime.GOOS, env("LHM_URL", "http://127.0.0.1:8085/metrics"), probe, docker, hwmon)
}

func discoveredCapabilities(kind, osType, lhmURL string, check func(string, string) bool, docker, hwmon bool) []string {
	var caps []string
	if check("http://127.0.0.1:9100/metrics", "hw_host_info") {
		caps = append(caps, "sim_daemon")
	}
	if check("http://127.0.0.1:9101/metrics", "node_exporter_build_info") {
		caps = append(caps, "node_exporter")
	}
	if check(lhmURL, "") {
		caps = append(caps, "lhm_windows")
	}
	if kind == "simulated" && docker {
		caps = append(caps, "docker_stats")
	}
	if kind != "simulated" && osType == "linux" && hwmon {
		caps = append(caps, "linux_hwmon")
	}
	if kind == "vm" || kind == "physical" {
		caps = append(caps, "hostmetrics")
	}
	return caps
}

type runner struct {
	mu          sync.Mutex
	dir, bin    string
	cmd         *exec.Cmd
	done        chan error
	current     []byte
	started     time.Time
	startupWait time.Duration
	lastHealth  *pb.ComponentHealth
	client      client.OpAMPClient
}

func (r *runner) health(ok bool, detail string) {
	if r.client == nil {
		return
	}
	h := &pb.ComponentHealth{Healthy: ok, LastError: detail, StatusTimeUnixNano: uint64(time.Now().UnixNano())}
	if ok {
		h.Status = "running"
		h.StartTimeUnixNano = uint64(r.started.UnixNano())
	} else {
		h.Status = "stopped"
	}
	r.lastHealth = h
	if err := r.client.SetHealth(h); err != nil {
		log.Print(err)
	}
}
func (r *runner) stop() {
	if r.cmd == nil {
		return
	}
	_ = terminate(r.cmd.Process)
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		_ = r.cmd.Process.Kill()
		<-r.done
	}
	r.cmd = nil
	r.done = nil
}
func (r *runner) start(path string) error {
	cmd := exec.Command(r.bin, "--config="+path)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return fmt.Errorf("collector exited during startup: %v", err)
	case <-time.After(r.startupDuration()):
	}
	r.cmd = cmd
	r.done = done
	r.started = time.Now()
	return nil
}
func (r *runner) startupDuration() time.Duration {
	if r.startupWait > 0 {
		return r.startupWait
	}
	return 10 * time.Second
}
func (r *runner) apply(ctx context.Context, data []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(data) == 0 || len(data) > 4<<20 {
		return errors.New("empty or oversized config")
	}
	candidate := filepath.Join(r.dir, "candidate.yaml")
	if err := atomicWrite(candidate, data); err != nil {
		return err
	}
	defer os.Remove(candidate)
	validationCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	check := exec.CommandContext(validationCtx, r.bin, "validate", "--config="+candidate)
	out, err := check.CombinedOutput()
	if err != nil {
		return fmt.Errorf("collector validation failed: %w: %s", err, out)
	}
	active := filepath.Join(r.dir, "active.yaml")
	old := r.current
	if len(old) > 0 {
		if err = atomicWrite(filepath.Join(r.dir, "last_known_good.yaml"), old); err != nil {
			return err
		}
	}
	if err = atomicWrite(active, data); err != nil {
		return err
	}
	r.stop()
	if err = r.start(active); err != nil {
		if len(old) > 0 {
			if restoreErr := atomicWrite(active, old); restoreErr != nil {
				r.health(false, "rollback persistence failed: "+restoreErr.Error())
				return fmt.Errorf("%w; rollback persistence failed: %v", err, restoreErr)
			}
			if e := r.start(active); e != nil {
				r.health(false, "rollback failed: "+e.Error())
			} else {
				r.health(true, "")
			}
		} else {
			_ = os.Remove(active)
			r.health(false, err.Error())
		}
		return err
	}
	r.current = append([]byte(nil), data...)
	r.health(true, "")
	return nil
}
func (r *runner) tick() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd != nil {
		select {
		case err := <-r.done:
			r.cmd = nil
			r.done = nil
			r.health(false, fmt.Sprintf("collector exited: %v", err))
		default:
			return
		}
	}
	if len(r.current) > 0 {
		if err := r.start(filepath.Join(r.dir, "active.yaml")); err != nil {
			r.health(false, err.Error())
		} else {
			r.health(true, "")
		}
	}
}
func (r *runner) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stop()
	r.health(false, "agent stopping")
}

func run(ctx context.Context) error {
	dir := stateDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	id, err := instanceID(dir)
	if err != nil {
		return err
	}
	r := &runner{dir: dir, bin: collector()}
	c := client.NewWebSocket(nil)
	r.client = c
	initialDescription := description(id)
	if err = c.SetAgentDescription(initialDescription); err != nil {
		return err
	}
	caps := pb.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig | pb.AgentCapabilities_AgentCapabilities_ReportsHealth | pb.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig | pb.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig
	if err = c.SetCapabilities(&caps); err != nil {
		return err
	}
	active, err := os.ReadFile(filepath.Join(dir, "active.yaml"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if len(active) == 0 {
		active = fallbackConfig(initialDescription)
	}
	if err = r.apply(ctx, active); err != nil {
		log.Printf("initial collector config: %v", err)
		lastGood, readErr := os.ReadFile(filepath.Join(dir, "last_known_good.yaml"))
		if readErr == nil && len(lastGood) > 0 {
			err = r.apply(ctx, lastGood)
		}
		if err != nil {
			if err = r.apply(ctx, fallbackConfig(initialDescription)); err != nil {
				log.Printf("fallback collector config: %v", err)
				r.health(false, err.Error())
			}
		}
	}
	defer r.close()
	configs := make(chan *pb.AgentRemoteConfig, 8)
	connected := make(chan struct{}, 1)
	var lastStatus *pb.RemoteConfigStatus
	settings := types.StartSettings{OpAMPServerURL: env("OPAMP_SERVER_URL", env("OPAMP_ENDPOINT", "ws://opamp-server:4320/v1/opamp")), InstanceUid: id, Callbacks: types.Callbacks{
		OnConnect: func(context.Context) {
			select {
			case connected <- struct{}{}:
			default:
			}
		},
		OnConnectFailed: func(_ context.Context, e error) { log.Printf("OpAMP connection: %v", e) },
		OnMessage: func(ctx context.Context, m *types.MessageData) {
			if m.RemoteConfig != nil {
				select {
				case configs <- m.RemoteConfig:
				case <-ctx.Done():
				}
			}
		},
		GetEffectiveConfig: func(context.Context) (*pb.EffectiveConfig, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return &pb.EffectiveConfig{ConfigMap: &pb.AgentConfigMap{ConfigMap: map[string]*pb.AgentConfigObject{"": {Body: append([]byte(nil), r.current...), ContentType: "text/yaml"}}}}, nil
		},
	}}
	if err = c.Start(ctx, settings); err != nil {
		return err
	}
	defer c.Stop(context.Background())
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	probeTick := time.NewTicker(60 * time.Second)
	defer probeTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-connected:
			r.mu.Lock()
			health := r.lastHealth
			r.mu.Unlock()
			resendState(c, health, lastStatus)
		case cfg := <-configs:
			status := &pb.RemoteConfigStatus{LastRemoteConfigHash: cfg.ConfigHash, Status: pb.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING}
			lastStatus = status
			_ = c.SetRemoteConfigStatus(status)
			var e error
			if len(cfg.ConfigHash) == 0 || cfg.Config == nil || len(cfg.Config.ConfigMap) != 1 || cfg.Config.ConfigMap[""] == nil {
				e = errors.New("expected one unnamed config with a hash")
			} else {
				e = r.apply(ctx, cfg.Config.ConfigMap[""].Body)
			}
			status = &pb.RemoteConfigStatus{LastRemoteConfigHash: cfg.ConfigHash, Status: pb.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED}
			if e != nil {
				status.Status = pb.RemoteConfigStatuses_RemoteConfigStatuses_FAILED
				status.ErrorMessage = e.Error()
			}
			lastStatus = status
			if err := c.SetRemoteConfigStatus(status); err != nil {
				log.Print(err)
			}
			if e == nil {
				_ = c.UpdateEffectiveConfig(ctx)
			}
		case <-ticker.C:
			r.tick()
		case <-probeTick.C:
			if err := c.SetAgentDescription(description(id)); err != nil {
				log.Print(err)
			}
		}
	}
}

type program struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *program) Start(service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		if err := run(ctx); err != nil {
			log.Print(err)
		}
	}()
	return nil
}
func (p *program) Stop(service.Service) error { p.cancel(); <-p.done; return nil }
func main() {
	p := &program{}
	s, err := service.New(p, &service.Config{Name: "telemetry-agent", DisplayName: "Telemetry Agent", Description: "Supervises the OpenTelemetry Collector", Arguments: []string{"run"}, EnvVars: serviceEnvironment()})
	if err != nil {
		log.Fatal(err)
	}
	action := "run"
	if len(os.Args) > 1 {
		action = os.Args[1]
	}
	switch action {
	case "install", "uninstall", "start", "stop":
		if err = service.Control(s, action); err != nil {
			log.Fatal(err)
		}
	case "run":
		if service.Interactive() {
			ctx, cancel := signal.NotifyContext(context.Background(), shutdownSignals()...)
			defer cancel()
			if err = run(ctx); err != nil {
				log.Fatal(err)
			}
		} else if err = s.Run(); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatalf("unknown command %q (use run, install, uninstall, start, stop)", action)
	}
}
