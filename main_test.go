package main

import (
	"math"
	"testing"
)

type recordedEvent struct {
	name, id, hwType string
	severity         int
}

type recordingEmitter struct {
	events []recordedEvent
}

func (r *recordingEmitter) emit(name, id, hwType string, severity int, _ string) {
	r.events = append(r.events, recordedEvent{name, id, hwType, severity})
}

func TestThermalTransitionsAndHysteresis(t *testing.T) {
	events := &recordingEmitter{}
	sim, _ := newSimulator(NodeConfig{}, events)
	for _, temp := range []float64{79, 80, 81, 95, 90, 89.9, 75, 74.9} {
		sim.state.CPUTemp = temp
		sim.updateThermals()
	}
	want := []recordedEvent{
		{"TemperatureAboveUpperNonCriticalThreshold", "cpu_01", "cpu", 13},
		{"TemperatureAboveUpperCriticalThreshold", "cpu_01", "cpu", 17},
		{"TemperatureAboveUpperNonCriticalThreshold", "cpu_01", "cpu", 13},
		{"TemperatureNormal", "cpu_01", "cpu", 9},
	}
	if len(events.events) != len(want) {
		t.Fatalf("CPU events = %v, want %v", events.events, want)
	}
	for i := range want {
		if events.events[i] != want[i] {
			t.Errorf("CPU event %d = %v, want %v", i, events.events[i], want[i])
		}
	}

	events.events = nil
	for _, temp := range []float64{69, 70, 80, 75, 74.9, 65, 64.9} {
		sim.state.Disks[0].Temperature = temp
		sim.updateThermals()
	}
	want = []recordedEvent{
		{"NVMeTemperatureWarning", "nvme_01", "physical_disk", 13},
		{"NVMeTemperatureCritical", "nvme_01", "physical_disk", 17},
		{"NVMeTemperatureWarning", "nvme_01", "physical_disk", 13},
		{"NVMeTemperatureNormal", "nvme_01", "physical_disk", 9},
	}
	if len(events.events) != len(want) {
		t.Fatalf("NVMe events = %v, want %v", events.events, want)
	}
	for i := range want {
		if events.events[i] != want[i] {
			t.Errorf("NVMe event %d = %v, want %v", i, events.events[i], want[i])
		}
	}
}

func TestFaultCountersAndRecovery(t *testing.T) {
	events := &recordingEmitter{}
	sim, reg := newSimulator(NodeConfig{}, events)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, family := range families {
		if family.GetName() == "hw_errors" {
			found = true
			if len(family.Metric) != 10 {
				t.Fatalf("initial hardware error series = %d, want 10", len(family.Metric))
			}
			for _, metric := range family.Metric {
				if metric.GetCounter().GetValue() != 0 {
					t.Fatal("initial hardware errors must be zero")
				}
			}
		}
	}
	if !found {
		t.Fatal("initial hardware errors are absent")
	}
	for range 2 {
		if err := sim.fault("ecc_fail", ""); err != nil {
			t.Fatal(err)
		}
		if err := sim.fault("disk_fail", ""); err != nil {
			t.Fatal(err)
		}
	}
	if got := sim.state.DIMMs[1]; got.Correctable != 20 || got.Uncorrectable != 2 {
		t.Fatalf("ECC counters = %+v", got)
	}
	if got := sim.state.Disks[0]; got.MediaErrors != 2 || got.Temperature < 75 {
		t.Fatalf("disk fault = %+v", got)
	}
	if len(events.events) != 4 {
		t.Fatalf("repeated faults emitted duplicate transitions: %v", events.events)
	}
	if err := sim.fault("reset", ""); err != nil {
		t.Fatal(err)
	}
	if sim.state.DIMMs[1].Correctable != 20 || sim.state.DIMMs[1].Uncorrectable != 2 || sim.state.Disks[0].MediaErrors != 2 {
		t.Fatal("reset must not reset counters")
	}
	families, err = reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "hw_errors" {
			continue
		}
		for _, metric := range family.Metric {
			labels := map[string]string{}
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			values[labels["hw_id"]+":"+labels["error_type"]] = metric.GetCounter().GetValue()
		}
	}
	if values["dimm_02:correctable"] != 20 || values["dimm_02:uncorrectable"] != 2 || values["nvme_01:media"] != 2 {
		t.Fatalf("exported counters after reset = %v", values)
	}
	if sim.state.Disks[0].thermal != 1 {
		t.Fatal("reset must not report thermal recovery while the disk is hot")
	}
	before := len(events.events)
	if err := sim.fault("reset", ""); err != nil {
		t.Fatal(err)
	}
	if len(events.events) != before {
		t.Fatal("repeated reset emitted recovery without a transition")
	}
	if err := sim.fault("ecc_fail", ""); err != nil {
		t.Fatal(err)
	}
	if sim.state.DIMMs[1].Correctable != 30 || sim.state.DIMMs[1].Uncorrectable != 3 {
		t.Fatal("ECC counters did not continue after reset")
	}
	if len(events.events) != before+2 {
		t.Fatal("new ECC fault after recovery did not emit both events")
	}
}

func TestNVMeWearWarningIsMonotonic(t *testing.T) {
	events := &recordingEmitter{}
	sim, _ := newSimulator(NodeConfig{}, events)
	sim.state.Disks[0].Wear = 0.8 - 1e-9
	sim.step(1, 100, 0, 0, 1)
	if sim.state.Disks[0].Wear < 0.8 || len(events.events) != 1 ||
		events.events[0] != (recordedEvent{"NVMeWearWarning", "nvme_01", "physical_disk", 13}) {
		t.Fatalf("wear threshold did not emit a warning: wear=%v events=%v", sim.state.Disks[0].Wear, events.events)
	}
	wear := sim.state.Disks[0].Wear
	sim.step(1, 100, 0, 0, 1)
	if sim.state.Disks[0].Wear <= wear || len(events.events) != 1 {
		t.Fatal("wear must increase without repeating the warning")
	}
	if err := sim.fault("reset", ""); err != nil {
		t.Fatal(err)
	}
	if sim.state.Disks[0].Wear <= wear || len(events.events) != 1 {
		t.Fatal("reset must not clear accumulated wear or its warning")
	}
}

func TestAllFansFailedHeatsCPU(t *testing.T) {
	healthy, _ := newSimulator(NodeConfig{}, &recordingEmitter{})
	failed, _ := newSimulator(NodeConfig{}, &recordingEmitter{})
	if err := failed.fault("fan_fail", "all"); err != nil {
		t.Fatal(err)
	}
	for range 60 {
		healthy.step(1, 70, 0, 0, 1)
		failed.step(1, 70, 0, 0, 1)
	}
	if failed.state.CPUTemp <= healthy.state.CPUTemp || failed.state.FanRPM != 0 {
		t.Fatalf("failed cooling: hot=%v healthy=%v airflow=%v", failed.state.CPUTemp, healthy.state.CPUTemp, failed.state.FanRPM)
	}
}

func TestFanFailureAndPSUFailover(t *testing.T) {
	events := &recordingEmitter{}
	sim, _ := newSimulator(NodeConfig{}, events)
	if err := sim.fault("psu_fail", ""); err != nil {
		t.Fatal(err)
	}
	if sim.state.PSUs[0].Power != 0 || sim.state.PSUs[1].Power != sim.state.PowerWatts {
		t.Fatal("surviving PSU must carry the complete load")
	}
	for range 20 {
		sim.step(1, 0, 0, 0, 1)
	}
	healthyFanRPM := sim.state.Fans[1].RPM
	if err := sim.fault("fan_fail", ""); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		sim.step(1, 50, 0, 0, 1)
	}
	if sim.state.Fans[0].RPM != 0 || sim.state.Fans[1].RPM <= healthyFanRPM || sim.state.FanRPM <= 0 {
		t.Fatalf("single fan failure did not stop the failed fan and ramp survivors: %+v", sim.state.Fans)
	}
	if err := sim.fault("fan_fail", "all"); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		sim.step(1, 50, 0, 0, 1)
	}
	if sim.state.FanRPM != 0 {
		t.Fatalf("all fans failed but airflow = %v", sim.state.FanRPM)
	}
	if err := sim.fault("reset", ""); err != nil {
		t.Fatal(err)
	}
	if math.Abs(sim.state.PSUs[0].Power-sim.state.PowerWatts/2) > 1e-9 || sim.state.PSUs[1].Power != sim.state.PSUs[0].Power {
		t.Fatal("reset must restore equal PSU load sharing")
	}
	for range 10 {
		sim.step(1, 50, 0, 0, 1)
	}
	for _, fan := range sim.state.Fans {
		if fan.Fault || fan.RPM <= 0 {
			t.Fatalf("fan did not recover: %+v", fan)
		}
	}
}
