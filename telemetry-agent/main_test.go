package main

import (
	"encoding/json"
	pb "github.com/open-telemetry/opamp-go/protobufs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceIDPersistsAndRejectsCorruption(t *testing.T) {
	dir := t.TempDir()
	a, err := instanceID(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := instanceID(dir)
	if err != nil || a != b {
		t.Fatalf("identity changed: %x %x %v", a, b, err)
	}
	if err = os.WriteFile(filepath.Join(dir, "instance-id"), []byte("not-an-id"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = instanceID(dir); err == nil {
		t.Fatal("corrupt identity was silently replaced")
	}
}
func TestFallbackPreservesIdentityAndSimTelemetry(t *testing.T) {
	t.Setenv("OTLP_GATEWAY_URL", "http://gateway:4317")
	desc := &pb.AgentDescription{
		IdentifyingAttributes:    []*pb.KeyValue{kv("host.name", "rack01-node01"), kv("host.ip", "192.0.2.1"), kv("dc.rack_id", "rack-test"), kv("host.kind", "simulated"), kv("os.type", "linux")},
		NonIdentifyingAttributes: []*pb.KeyValue{kv("agent.capabilities", "sim_daemon,node_exporter")},
	}
	var cfg map[string]any
	if err := json.Unmarshal(fallbackConfig(desc), &cfg); err != nil {
		t.Fatal(err)
	}
	receivers := cfg["receivers"].(map[string]any)
	if receivers["prometheus"] == nil || receivers["redis"] == nil || receivers["otlp"] == nil {
		t.Fatalf("missing simulation telemetry: %v", receivers)
	}
	if receivers["hostmetrics"] != nil {
		t.Fatal("simulated fallback unexpectedly scrapes hostmetrics")
	}
	text := string(fallbackConfig(desc))
	for _, want := range []string{"rack01-node01", "192.0.2.1", "rack-test", "host.kind", "simulated", "os.type", "localhost:9100", "localhost:9101", "gateway:4317"} {
		if !strings.Contains(text, want) {
			t.Errorf("fallback missing %s", want)
		}
	}
	if strings.Contains(text, "http://gateway") {
		t.Fatal("gRPC endpoint contains URL scheme")
	}
}

func TestVMFallbackDoesNotBindGatewayPorts(t *testing.T) {
	desc := &pb.AgentDescription{
		IdentifyingAttributes:    []*pb.KeyValue{kv("host.name", "vm"), kv("host.ip", "192.0.2.1"), kv("dc.rack_id", "rack-dc2"), kv("host.kind", "vm"), kv("os.type", "windows")},
		NonIdentifyingAttributes: []*pb.KeyValue{kv("agent.capabilities", "hostmetrics")},
	}
	var cfg map[string]any
	if err := json.Unmarshal(fallbackConfig(desc), &cfg); err != nil {
		t.Fatal(err)
	}
	receivers := cfg["receivers"].(map[string]any)
	if receivers["otlp"] != nil || receivers["hostmetrics"] == nil {
		t.Fatalf("VM fallback must collect host metrics without binding OTLP ports: %v", receivers)
	}
}

func TestServiceEnvironmentOnlyPersistsAllowedSettings(t *testing.T) {
	t.Setenv("OPAMP_SERVER_URL", "ws://example:4320/v1/opamp")
	t.Setenv("COLLECTOR_PATH", `C:\otelcol.exe`)
	t.Setenv("STATE_DIR", `C:\agent`)
	t.Setenv("UNRELATED_SECRET", "secret")
	values := serviceEnvironment()
	for _, key := range []string{"OPAMP_SERVER_URL", "COLLECTOR_PATH", "STATE_DIR"} {
		if values[key] != os.Getenv(key) {
			t.Errorf("%s was not persisted", key)
		}
	}
	if _, ok := values["UNRELATED_SECRET"]; ok {
		t.Fatal("persisted unrelated secret")
	}
}

type testReporter struct {
	desc   *pb.AgentDescription
	health *pb.ComponentHealth
	status []*pb.RemoteConfigStatus
}

func (r *testReporter) AgentDescription() *pb.AgentDescription           { return r.desc }
func (r *testReporter) SetAgentDescription(d *pb.AgentDescription) error { r.desc = d; return nil }
func (r *testReporter) SetHealth(h *pb.ComponentHealth) error            { r.health = h; return nil }
func (r *testReporter) SetRemoteConfigStatus(s *pb.RemoteConfigStatus) error {
	r.status = append(r.status, s)
	return nil
}
func TestReconnectResendsSnapshot(t *testing.T) {
	d := &pb.AgentDescription{IdentifyingAttributes: []*pb.KeyValue{kv("host.name", "node")}}
	h := &pb.ComponentHealth{Healthy: true}
	s := &pb.RemoteConfigStatus{LastRemoteConfigHash: []byte("hash"), Status: pb.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, ErrorMessage: "invalid config"}
	r := &testReporter{desc: d}
	resendState(r, h, s)
	if r.desc != d || r.health != h || len(r.status) != 2 || r.status[1] != s {
		t.Fatalf("reconnect lost state: %#v", r)
	}
}

func TestCapabilitiesRespectKindAndEndpoints(t *testing.T) {
	check := func(url, marker string) bool {
		switch url {
		case "http://127.0.0.1:9100/metrics":
			return marker == "hw_host_info"
		case "http://127.0.0.1:9101/metrics", "http://custom:8085/metrics":
			return true
		default:
			t.Errorf("unexpected probe: %s", url)
			return false
		}
	}
	for _, tc := range []struct{ kind, osType, want string }{
		{"simulated", "linux", "sim_daemon,node_exporter,lhm_windows,docker_stats"},
		{"vm", "linux", "sim_daemon,node_exporter,lhm_windows,linux_hwmon,hostmetrics"},
		{"physical", "windows", "sim_daemon,node_exporter,lhm_windows,hostmetrics"},
	} {
		got := strings.Join(discoveredCapabilities(tc.kind, tc.osType, "http://custom:8085/metrics", check, true, true), ",")
		if got != tc.want {
			t.Errorf("%s/%s: got %s, want %s", tc.kind, tc.osType, got, tc.want)
		}
	}
}

func TestSimulatorMetricsAreNotNodeExporter(t *testing.T) {
	check := func(url, marker string) bool {
		return url == "http://127.0.0.1:9101/metrics" && strings.Contains("hw_host_info 1", marker)
	}
	caps := discoveredCapabilities("physical", "windows", "http://127.0.0.1:8085/metrics", check, false, false)
	if strings.Contains(strings.Join(caps, ","), "node_exporter") {
		t.Fatal("simulator metrics were detected as node exporter")
	}
}

func TestHostKindOverride(t *testing.T) {
	for _, kind := range []string{"simulated", "vm", "physical"} {
		t.Setenv("AGENT_MODE", kind)
		if got := hostKind(); got != kind {
			t.Fatalf("got %s, want %s", got, kind)
		}
	}
}
