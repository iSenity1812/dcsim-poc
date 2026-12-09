package main

import (
 "bytes"
 "context"
 "encoding/hex"
 "encoding/json"
 "log"
 "net/http"
 "sort"
 "sync"
 "time"

 "github.com/open-telemetry/opamp-go/protobufs"
 "github.com/open-telemetry/opamp-go/server"
 servertypes "github.com/open-telemetry/opamp-go/server/types"
)

type agent struct {
 InstanceUID string `json:"instance_uid"`
 Identifying map[string]string `json:"identifying_attributes"`
 NonIdentifying map[string]string `json:"non_identifying_attributes"`
 Capabilities uint64 `json:"opamp_capabilities"`
 Connected bool `json:"connected"`
 LastSeen time.Time `json:"last_seen"`
 ConfigHash string `json:"config_hash,omitempty"`
 ConfigError string `json:"config_error,omitempty"`
 RemoteConfigStatus *protobufs.RemoteConfigStatus `json:"remote_config_status,omitempty"`
 Health *protobufs.ComponentHealth `json:"health,omitempty"`
}
type registry struct { mu sync.Mutex; agents map[string]*agent; connections map[servertypes.Connection]map[string]bool }
func newRegistry() *registry { return &registry{agents:map[string]*agent{},connections:map[servertypes.Connection]map[string]bool{}} }
func attributes(v []*protobufs.KeyValue) map[string]string { m:=map[string]string{}; for _,kv:=range v { if kv != nil && kv.Value != nil { m[kv.Key]=kv.Value.GetStringValue() } }; return m }
func (r *registry) message(_ context.Context, conn servertypes.Connection, msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
 if len(msg.InstanceUid)!=16 { return nil }
 uid:=hex.EncodeToString(msg.InstanceUid)
 r.mu.Lock(); defer r.mu.Unlock()
 a:=r.agents[uid]; if a==nil { a=&agent{InstanceUID:uid}; r.agents[uid]=a }
 if r.connections[conn]==nil { r.connections[conn]=map[string]bool{} }; r.connections[conn][uid]=true
 a.Connected=msg.AgentDisconnect==nil; a.LastSeen=time.Now().UTC(); a.Capabilities=msg.Capabilities
 if d:=msg.AgentDescription; d!=nil { a.Identifying=attributes(d.IdentifyingAttributes); a.NonIdentifying=attributes(d.NonIdentifyingAttributes) }
 if msg.Health!=nil { a.Health=msg.Health }
 if msg.RemoteConfigStatus!=nil { a.RemoteConfigStatus=msg.RemoteConfigStatus }
 if msg.AgentDisconnect!=nil { delete(r.connections[conn],uid); return nil }
 response:=&protobufs.ServerToAgent{InstanceUid:msg.InstanceUid,Capabilities:7}
 if a.Identifying==nil { return response }
 attrs:=make(map[string]string,len(a.Identifying)+len(a.NonIdentifying)); for k,v:=range a.NonIdentifying { attrs[k]=v }; for k,v:=range a.Identifying { attrs[k]=v }
 body,hash,err:=collectorConfig(attrs); if err!=nil { a.ConfigError=err.Error(); return response }
 a.ConfigError=""; a.ConfigHash=hex.EncodeToString(hash)
 if a.RemoteConfigStatus==nil || !bytes.Equal(a.RemoteConfigStatus.LastRemoteConfigHash,hash) {
  response.RemoteConfig=&protobufs.AgentRemoteConfig{ConfigHash:hash,Config:&protobufs.AgentConfigMap{ConfigMap:map[string]*protobufs.AgentConfigObject{"":{Body:body,ContentType:"text/yaml"}}}}
 }
 return response
}
func (r *registry) close(conn servertypes.Connection) { r.mu.Lock(); defer r.mu.Unlock(); for uid:=range r.connections[conn] { active:=false; for other,ids:=range r.connections { if other!=conn && ids[uid] { active=true; break } }; if !active { r.agents[uid].Connected=false } }; delete(r.connections,conn) }
func (r *registry) list(w http.ResponseWriter, req *http.Request) { if req.Method!=http.MethodGet { w.Header().Set("Allow","GET"); http.Error(w,"method not allowed",http.StatusMethodNotAllowed); return }; r.mu.Lock(); defer r.mu.Unlock(); agents:=make([]*agent,0,len(r.agents)); for _,a:=range r.agents { agents=append(agents,a) }; sort.Slice(agents,func(i,j int)bool{return agents[i].InstanceUID<agents[j].InstanceUID}); w.Header().Set("Content-Type","application/json"); if err:=json.NewEncoder(w).Encode(agents); err!=nil { log.Printf("encoding agents: %v",err) } }
func main() {
 r:=newRegistry(); s:=server.New(nil)
 handler, connContext, err:=s.Attach(server.Settings{Callbacks:servertypes.Callbacks{OnConnecting:func(*http.Request) servertypes.ConnectionResponse { return servertypes.ConnectionResponse{Accept:true,ConnectionCallbacks:servertypes.ConnectionCallbacks{OnMessage:r.message,OnConnectionClose:r.close}} }}}); if err!=nil { log.Fatal(err) }
 mux:=http.NewServeMux(); mux.HandleFunc("/v1/opamp",handler); mux.HandleFunc("/api/agents",r.list)
 log.Print("OpAMP server listening on :4320"); log.Fatal((&http.Server{Addr:":4320",Handler:mux,ConnContext:connContext,ReadHeaderTimeout:10*time.Second}).ListenAndServe())
}
