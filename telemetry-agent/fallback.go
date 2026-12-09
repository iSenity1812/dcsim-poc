package main

import (
	"encoding/json"
	"net/url"
	"strings"

	pb "github.com/open-telemetry/opamp-go/protobufs"
)

type configObject = map[string]any

func attributeMap(attrs []*pb.KeyValue) map[string]string {
	result := make(map[string]string, len(attrs))
	for _, a := range attrs {
		if a != nil && a.Value != nil {
			result[a.Key] = a.Value.GetStringValue()
		}
	}
	return result
}
func fallbackConfig(desc *pb.AgentDescription) []byte {
	ident := attributeMap(desc.IdentifyingAttributes)
	non := attributeMap(desc.NonIdentifyingAttributes)
	caps := map[string]bool{}
	for _, capability := range strings.Split(non["agent.capabilities"], ",") {
		caps[capability] = true
	}
	safe := func(v string) string { return strings.ReplaceAll(v, "$", "$$") }
	endpoint := env("OTLP_GATEWAY_URL", env("OTLP_GATEWAY_ENDPOINT", "otel-gateway:4317"))
	tls := !strings.HasPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://")
	receivers := configObject{}
	processors := configObject{"batch": configObject{}}
	attributes := []configObject{}
	for _, k := range []string{"host.name", "host.ip", "dc.rack_id", "host.kind", "os.type"} {
		attributes = append(attributes, configObject{"key": k, "value": safe(ident[k]), "action": "upsert"})
	}
	processors["resource"] = configObject{"attributes": attributes}
	pipeline := func(rs []string, ps []string) configObject {
		return configObject{"receivers": rs, "processors": ps, "exporters": []string{"otlp"}}
	}
	pipelines := configObject{}
	metrics := []string{}
	if ident["host.kind"] == "simulated" {
		receivers["otlp"] = configObject{"protocols": configObject{"grpc": configObject{"endpoint": "0.0.0.0:4317"}, "http": configObject{"endpoint": "0.0.0.0:4318"}}}
		pipelines["logs"] = pipeline([]string{"otlp"}, []string{"resource", "batch"})
		metrics = append(metrics, "otlp")
	}
	scrape := []configObject{}
	add := func(name, target, path, scheme string) {
		scrape = append(scrape, configObject{"job_name": name, "scrape_interval": "5s", "metrics_path": path, "scheme": scheme, "static_configs": []configObject{{"targets": []string{safe(target)}}}})
	}
	if caps["sim_daemon"] || ident["host.kind"] == "simulated" {
		add("sim-hardware", "localhost:9100", "/metrics", "http")
	}
	if caps["node_exporter"] || ident["host.kind"] == "simulated" {
		add("node-exporter", "localhost:9101", "/metrics", "http")
	}
	if caps["lhm_windows"] {
		raw := non["agent.lhm_url"]
		if raw == "" {
			raw = "http://127.0.0.1:8085/metrics"
		}
		if u, err := url.Parse(raw); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			path := u.EscapedPath()
			if path == "" {
				path = "/metrics"
			}
			add("lhm", u.Host, path, u.Scheme)
		}
	}
	if len(scrape) > 0 {
		receivers["prometheus"] = configObject{"config": configObject{"scrape_configs": scrape}}
		metrics = append(metrics, "prometheus")
	}
	if ident["host.kind"] == "simulated" && ident["host.name"] == "rack01-node01" {
		receivers["redis"] = configObject{"endpoint": "localhost:6379", "collection_interval": "5s"}
		metrics = append(metrics, "redis")
	}
	if caps["hostmetrics"] || caps["linux_hwmon"] {
		scrapers := configObject{}
		if caps["hostmetrics"] {
			scrapers["cpu"] = configObject{}
			scrapers["memory"] = configObject{}
			scrapers["disk"] = configObject{}
			scrapers["network"] = configObject{}
		}
		if caps["linux_hwmon"] {
			scrapers["hardware"] = configObject{}
		}
		receivers["hostmetrics"] = configObject{"collection_interval": "10s", "scrapers": scrapers}
		metrics = append(metrics, "hostmetrics")
	}
	pipelines["metrics"] = pipeline(metrics, []string{"resource", "batch"})
	if caps["docker_stats"] {
		receivers["docker_stats"] = configObject{"endpoint": "unix:///var/run/docker.sock", "collection_interval": "5s", "container_labels_to_resource_attributes": []configObject{{"strict": "dcsim.node"}, {"strict": "dcsim.role"}}}
		name, _ := json.Marshal(safe(ident["host.name"]))
		processors["filter/only_this_node"] = configObject{"error_mode": "ignore", "metrics": configObject{"datapoint": []string{"resource.attributes[\"container.label.dcsim.node\"] != " + string(name)}}}
		pipelines["metrics/docker"] = pipeline([]string{"docker_stats"}, []string{"filter/only_this_node", "resource", "batch"})
	}
	cfg := configObject{"receivers": receivers, "processors": processors, "exporters": configObject{"otlp": configObject{"endpoint": safe(endpoint), "tls": configObject{"insecure": tls}}}, "service": configObject{"pipelines": pipelines}}
	data, _ := json.Marshal(cfg)
	return data
}
