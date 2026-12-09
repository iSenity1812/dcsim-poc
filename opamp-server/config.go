package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

type object = map[string]any

// Each optional component is emitted only when its capability selected it.
// The YAML encoder quotes all dynamic scalars, including OTTL expressions.
var configTemplate = template.Must(template.New("collector").Funcs(template.FuncMap{
	"yaml": func(v any, spaces int) (string, error) {
		b, err := yaml.Marshal(v)
		if err != nil {
			return "", err
		}
		prefix := strings.Repeat(" ", spaces)
		return prefix + strings.ReplaceAll(strings.TrimSuffix(string(b), "\n"), "\n", "\n"+prefix) + "\n", nil
	},
}).Parse(`receivers:
{{with index .receivers "prometheus"}}  prometheus:
{{yaml . 4}}{{end}}{{with index .receivers "prometheus/lhm"}}  prometheus/lhm:
{{yaml . 4}}{{end}}{{with index .receivers "redis"}}  redis:
{{yaml . 4}}{{end}}{{with index .receivers "otlp"}}  otlp:
{{yaml . 4}}{{end}}{{with index .receivers "docker_stats"}}  docker_stats:
{{yaml . 4}}{{end}}{{with index .receivers "hostmetrics"}}  hostmetrics:
{{yaml . 4}}{{end}}processors:
  batch: {}
  resource:
{{yaml (index .processors "resource") 4}}{{with index .processors "filter/only_this_node"}}  filter/only_this_node:
{{yaml . 4}}{{end}}{{with index .processors "transform/lhm"}}  transform/lhm:
{{yaml . 4}}{{end}}{{with index .processors "metricstransform/dashboard"}}  metricstransform/dashboard:
{{yaml . 4}}{{end}}{{with index .processors "transform/dashboard"}}  transform/dashboard:
{{yaml . 4}}{{end}}exporters:
  otlp:
{{yaml (index .exporters "otlp") 4}}service:
  pipelines:
{{with index .pipelines "metrics/host"}}    metrics/host:
{{yaml . 6}}{{end}}{{with index .pipelines "metrics/docker"}}    metrics/docker:
{{yaml . 6}}{{end}}{{with index .pipelines "metrics/lhm"}}    metrics/lhm:
{{yaml . 6}}{{end}}{{with index .pipelines "metrics/system"}}    metrics/system:
{{yaml . 6}}{{end}}{{with index .pipelines "traces"}}    traces:
{{yaml . 6}}{{end}}{{with index .pipelines "logs"}}    logs:
{{yaml . 6}}{{end}}`))

func collectorConfig(attrs map[string]string) ([]byte, []byte, error) {
	for _, k := range []string{"host.name", "host.ip", "dc.rack_id", "host.kind", "os.type"} {
		if attrs[k] == "" {
			return nil, nil, fmt.Errorf("missing %s", k)
		}
	}
	caps := map[string]bool{}
	for _, c := range strings.Split(attrs["agent.capabilities"], ",") {
		c = strings.TrimSpace(c)
		switch c {
		case "sim_daemon", "node_exporter", "lhm_windows", "docker_stats", "linux_hwmon", "hostmetrics":
			caps[c] = true
		default:
			return nil, nil, fmt.Errorf("unknown capability %q", c)
		}
	}
	if caps["linux_hwmon"] && attrs["os.type"] != "linux" {
		return nil, nil, fmt.Errorf("linux_hwmon requires linux")
	}
	endpoint := attrs["agent.otlp_gateway_url"]
	if endpoint == "" {
		endpoint = "otel-gateway:4317"
	}
	insecure := true
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, fmt.Errorf("invalid OTLP gateway URL")
		}
		insecure = u.Scheme == "http"
		endpoint = u.Host
	}
	if _, _, err := net.SplitHostPort(endpoint); err != nil {
		return nil, nil, fmt.Errorf("invalid OTLP gateway endpoint: %w", err)
	}
	// Collector environment expansion also applies inside quoted configuration strings.
	safe := func(s string) string { return strings.ReplaceAll(s, "$", "$$") }
	endpoint = safe(endpoint)
	receivers := object{}
	exporters := object{"otlp": object{"endpoint": endpoint, "tls": object{"insecure": insecure}}}
	processors := object{"batch": object{}}
	pipelines := object{}
	var resourceAttrs []object
	for _, k := range []string{"host.name", "host.ip", "dc.rack_id", "host.kind", "os.type"} {
		resourceAttrs = append(resourceAttrs, object{"key": k, "value": safe(attrs[k]), "action": "upsert"})
	}
	processors["resource"] = object{"attributes": resourceAttrs}
	pipeline := func(rs, ps []string) object {
		return object{"receivers": rs, "processors": ps, "exporters": []string{"otlp"}}
	}
	hostReceivers := []string{}
	scrape := []object{}
	addScrape := func(name, target, path, scheme string) {
		scrape = append(scrape, object{"job_name": name, "scrape_interval": "5s", "metrics_path": path, "scheme": scheme, "static_configs": []object{{"targets": []string{safe(target)}}}})
	}
	if caps["sim_daemon"] {
		addScrape("sim-hardware", "localhost:9100", "/metrics", "http")
	}
	if caps["node_exporter"] {
		addScrape("node-exporter", "localhost:9101", "/metrics", "http")
		scrape[len(scrape)-1]["metric_relabel_configs"] = []object{{"source_labels": []string{"__name__"}, "regex": "(node_|go_|process_|promhttp_).*", "action": "keep"}}
	}
	if caps["lhm_windows"] {
		raw := attrs["agent.lhm_url"]
		if raw == "" {
			raw = "http://127.0.0.1:8085/metrics"
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, fmt.Errorf("invalid LHM URL")
		}
		path := u.EscapedPath()
		if path == "" {
			path = "/metrics"
		}
		path = safe(path)
		receivers["prometheus/lhm"] = object{"config": object{"scrape_configs": []object{{"job_name": "lhm", "scrape_interval": "5s", "metrics_path": path, "scheme": u.Scheme, "static_configs": []object{{"targets": []string{safe(u.Host)}}}}}}}
		processors["transform/lhm"] = object{"error_mode": "ignore", "metric_statements": []object{
			{"statements": []string{
				`set(datapoint.attributes["hw_type"], "cpu") where IsMatch(metric.name, "^lhm_cpu_temperature_celsius")`,
				`set(datapoint.attributes["hw_type"], "gpu") where IsMatch(metric.name, "^lhm_gpu.*_temperature_celsius")`,
				`set(datapoint.attributes["hw_type"], "fan") where IsMatch(metric.name, "^lhm_.*_fan_rpm")`,
				`set(datapoint.attributes["hw_type"], "cpu") where IsMatch(metric.name, "^lhm_cpu_power_watts")`,
				`set(datapoint.attributes["hw_type"], "gpu") where IsMatch(metric.name, "^lhm_gpu.*_power_watts")`,
				`set(datapoint.attributes["hw_type"], "psu") where IsMatch(metric.name, "^lhm_psu_power_watts")`,
				`set(datapoint.attributes["hw_type"], "motherboard") where IsMatch(metric.name, "^lhm_motherboard_temperature_celsius")`,
				`set(datapoint.attributes["hw_type"], "storage") where IsMatch(metric.name, "^lhm_storage_temperature_celsius")`,
				`set(datapoint.attributes["hw_type"], "psu") where IsMatch(metric.name, "^lhm_psu_temperature_celsius")`,
			}},
			{"statements": []string{
				`set(metric.name, "hw_temperature") where IsMatch(metric.name, "^lhm_.*_temperature_celsius")`,
				`set(metric.name, "hw_fan_speed") where IsMatch(metric.name, "^lhm_.*_fan_rpm")`,
				`set(metric.name, "hw_power") where IsMatch(metric.name, "^lhm_.*_power_watts")`,
			}},
		}}
		pipelines["metrics/lhm"] = pipeline([]string{"prometheus/lhm"}, []string{"resource", "transform/lhm", "batch"})
	}
	if len(scrape) > 0 {
		receivers["prometheus"] = object{"config": object{"scrape_configs": scrape}}
		hostReceivers = append(hostReceivers, "prometheus")
	}
	if caps["sim_daemon"] {
		receivers["otlp"] = object{"protocols": object{"grpc": object{"endpoint": "0.0.0.0:4317"}, "http": object{"endpoint": "0.0.0.0:4318"}}}
		hostReceivers = append(hostReceivers, "otlp")
		if attrs["host.name"] == "rack01-node01" {
			receivers["redis"] = object{"endpoint": "localhost:6379", "collection_interval": "5s"}
			hostReceivers = append(hostReceivers, "redis")
		}
		pipelines["logs"] = pipeline([]string{"otlp"}, []string{"resource", "batch"})
		pipelines["traces"] = pipeline([]string{"otlp"}, []string{"resource", "batch"})
	}
	if len(hostReceivers) > 0 {
		pipelines["metrics/host"] = pipeline(hostReceivers, []string{"resource", "batch"})
	}
	if caps["docker_stats"] {
		dockerEndpoint := "unix:///var/run/docker.sock"
		if attrs["os.type"] == "windows" {
			dockerEndpoint = "npipe:////./pipe/docker_engine"
		}
		receivers["docker_stats"] = object{"endpoint": dockerEndpoint, "collection_interval": "5s", "container_labels_to_resource_attributes": []object{{"strict": "dcsim.node"}, {"strict": "dcsim.role"}}}
		// OTTL string literals must be escaped independently of the JSON config.
		name, _ := json.Marshal(safe(attrs["host.name"]))
		processors["filter/only_this_node"] = object{"error_mode": "ignore", "metrics": object{"datapoint": []string{fmt.Sprintf("resource.attributes[\"container.label.dcsim.node\"] != %s", name)}}}
		pipelines["metrics/docker"] = pipeline([]string{"docker_stats"}, []string{"filter/only_this_node", "resource", "batch"})
	}
	if caps["hostmetrics"] || caps["linux_hwmon"] {
		scrapers := object{}
		if caps["hostmetrics"] {
			scrapers["cpu"] = object{"metrics": object{"system.cpu.utilization": object{"enabled": true}}}
			scrapers["memory"] = object{"metrics": object{"system.memory.limit": object{"enabled": true}}}
			for _, k := range []string{"disk", "filesystem", "network"} {
				scrapers[k] = object{}
			}
		}
		if caps["linux_hwmon"] {
			scrapers["hardware"] = object{}
		}
		receivers["hostmetrics"] = object{"collection_interval": "5s", "scrapers": scrapers}
		ps := []string{"resource"}
		if caps["hostmetrics"] {
			processors["metricstransform/dashboard"] = object{"transforms": []object{
				{"include": "system.cpu.utilization", "action": "update", "operations": []object{{"action": "delete_label_value", "label": "state", "label_value": "idle"}, {"action": "aggregate_labels", "label_set": []string{"state"}, "aggregation_type": "mean"}, {"action": "aggregate_labels", "label_set": []string{}, "aggregation_type": "sum"}}},
			}}
			processors["transform/dashboard"] = object{"error_mode": "ignore", "metric_statements": []object{
				{"statements": []string{`set(metric.unit, "") where metric.name == "system.cpu.utilization" or metric.name == "system.memory.usage" or metric.name == "system.memory.limit"`, `convert_sum_to_gauge() where metric.name == "system.memory.usage" or metric.name == "system.memory.limit"`}},
			}}
			ps = append(ps, "metricstransform/dashboard", "transform/dashboard")
		}
		ps = append(ps, "batch")
		pipelines["metrics/system"] = pipeline([]string{"hostmetrics"}, ps)
	}
	if len(pipelines) == 0 {
		return nil, nil, fmt.Errorf("no usable capabilities")
	}
	var rendered bytes.Buffer
	err := configTemplate.Execute(&rendered, object{"receivers": receivers, "processors": processors, "exporters": exporters, "pipelines": pipelines})
	if err != nil {
		return nil, nil, err
	}
	body := rendered.Bytes()
	hash := sha256.Sum256(body)
	return body, hash[:], nil
}
