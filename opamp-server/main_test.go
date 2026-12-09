package main

import (
 "bytes"
 "context"
 "net/http/httptest"
 "os"
 "path/filepath"
 "strings"
 "testing"

 "github.com/open-telemetry/opamp-go/protobufs"
 "gopkg.in/yaml.v3"
)

func testAttrs() map[string]string { return map[string]string{"host.name":"rack01-node01","host.ip":"10.0.0.1","dc.rack_id":"rack-01","host.kind":"sim","os.type":"linux","agent.capabilities":"sim_daemon,node_exporter,docker_stats"} }
func TestSimulatorConfig(t *testing.T) {
 a:=testAttrs(); b,h,err:=collectorConfig(a); if err!=nil { t.Fatal(err) }; var c map[string]any; if err=yaml.Unmarshal(b,&c); err!=nil { t.Fatal(err) }
 receivers:=c["receivers"].(map[string]any); if receivers["redis"]==nil || receivers["otlp"]==nil { t.Fatal("node01 must receive redis and OTLP") }
 if !strings.Contains(string(b),"0.0.0.0:4318") || !strings.Contains(string(b),"localhost:9100") { t.Fatal("missing simulator endpoints") }
 b2,h2,err:=collectorConfig(a); if err!=nil || !bytes.Equal(b,b2) || !bytes.Equal(h,h2) { t.Fatal("configuration and hash must be stable") }
 a["host.name"]="rack01-node02"; b2,h2,err=collectorConfig(a); if err!=nil || bytes.Equal(h,h2) { t.Fatal("config hash must change") }; c=nil; if err=yaml.Unmarshal(b2,&c); err!=nil { t.Fatal(err) }; if c["receivers"].(map[string]any)["redis"]!=nil { t.Fatal("redis must be exclusive to node01") }
}
func TestHostMetricsAndValidation(t *testing.T) {
 a:=testAttrs(); a["agent.capabilities"]="hostmetrics,linux_hwmon"; b,_,err:=collectorConfig(a); if err!=nil { t.Fatal(err) }
 for _,s:=range []string{"system.cpu.utilization","system.memory.limit","hardware"} { if !bytes.Contains(b,[]byte(s)) { t.Fatalf("missing %s",s) } }
 a["agent.capabilities"]="hostmetrics,typo"; if _,_,err=collectorConfig(a); err==nil { t.Fatal("unknown capability accepted") }
 a["agent.capabilities"]="linux_hwmon"; a["os.type"]="windows"; if _,_,err=collectorConfig(a); err==nil { t.Fatal("linux hwmon accepted on windows") }
}
func TestExternalLHMAndNodeExporter(t *testing.T) {
 a:=testAttrs(); a["agent.capabilities"]="node_exporter,lhm_windows"; a["agent.lhm_url"]="http://sensor.example:8085/metrics"
 b,_,err:=collectorConfig(a); if err!=nil { t.Fatal(err) }
 var cfg map[string]any; if err=yaml.Unmarshal(b,&cfg); err!=nil { t.Fatal(err) }
 receivers:=cfg["receivers"].(map[string]any)
 for name,target:=range map[string]string{"prometheus":"localhost:9101","prometheus/lhm":"sensor.example:8085"} {
  receiver:=receivers[name].(map[string]any); scrape:=receiver["config"].(map[string]any)["scrape_configs"].([]any)[0].(map[string]any)
  actual:=scrape["static_configs"].([]any)[0].(map[string]any)["targets"].([]any)[0]
  if actual!=target { t.Fatalf("%s target = %v, want %s",name,actual,target) }
 }
 transform:=cfg["processors"].(map[string]any)["transform/lhm"].(map[string]any)
 groups:=transform["metric_statements"].([]any)
 statements:=groups[1].(map[string]any)["statements"].([]any)
 for _,metric:=range []string{"hw_temperature","hw_fan_speed","hw_power"} {
  found:=false; for _,s:=range statements { if strings.Contains(s.(string),metric) { found=true } }; if !found { t.Fatalf("missing mapping for %s",metric) }
 }
}
func TestRenderFixtures(t *testing.T) {
 cases:=[]struct{name,caps string}{
  {"sim","sim_daemon,node_exporter,docker_stats"},
  {"vm","hostmetrics"},
  {"lhm-hwmon","lhm_windows,linux_hwmon"},
 }
 for _,tc:=range cases { t.Run(tc.name,func(t *testing.T){
  a:=testAttrs(); a["agent.capabilities"]=tc.caps
  b,_,err:=collectorConfig(a); if err!=nil { t.Fatal(err) }
  var cfg map[string]any; if err=yaml.Unmarshal(b,&cfg); err!=nil { t.Fatal(err) }
  if dir:=os.Getenv("CONFIG_FIXTURE_DIR"); dir!="" { if err=os.WriteFile(filepath.Join(dir,tc.name+".yaml"),b,0600); err!=nil { t.Fatal(err) } }
 }) }
}
func TestRegistryStatusAndDisconnect(t *testing.T) {
 r:=newRegistry(); m:=&protobufs.AgentToServer{InstanceUid:bytes.Repeat([]byte{1},16),AgentDescription:&protobufs.AgentDescription{}}
 for k,v:=range testAttrs() { kv:=&protobufs.KeyValue{Key:k,Value:&protobufs.AnyValue{Value:&protobufs.AnyValue_StringValue{StringValue:v}}}; if strings.HasPrefix(k,"agent.") { m.AgentDescription.NonIdentifyingAttributes=append(m.AgentDescription.NonIdentifyingAttributes,kv) } else { m.AgentDescription.IdentifyingAttributes=append(m.AgentDescription.IdentifyingAttributes,kv) } }
 response:=r.message(context.Background(),nil,m); if response.RemoteConfig==nil { t.Fatal("expected config offer") }
 m.AgentDescription=nil; m.RemoteConfigStatus=&protobufs.RemoteConfigStatus{LastRemoteConfigHash:response.RemoteConfig.ConfigHash}; if got:=r.message(context.Background(),nil,m); got.RemoteConfig!=nil { t.Fatal("unchanged config offered again") }
 r.close(nil); w:=httptest.NewRecorder(); r.list(w,httptest.NewRequest("GET","/api/agents",nil)); if w.Code!=200 || !strings.Contains(w.Body.String(),`"connected":false`) { t.Fatalf("bad agent state: %s",w.Body.String()) }
}
