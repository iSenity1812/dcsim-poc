package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type Order struct { ID string `json:"id"`; SKU string `json:"sku"`; Quantity int `json:"quantity"`; Status string `json:"status"` }
var orders sync.Map
var client = &http.Client{Timeout: 2500 * time.Millisecond}
var tracer trace.Tracer

func initTelemetry() func(context.Context) error {
	name := "svc2-go"
	host, rack := env("NODE_HOSTNAME", "unknown"), env("RACK_ID", "unknown")
	exporter, err := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL(env("OTEL_EXPORTER_OTLP_ENDPOINT", "http://otel-gateway:4318")))
	if err != nil { jsonLog("ERROR", "OTLP trace exporter unavailable", nil, map[string]any{"error":err.Error()}); return func(context.Context) error{return nil} }
	res, _ := resource.New(context.Background(), resource.WithAttributes(attribute.String("service.name",name),attribute.String("host.name",host),attribute.String("dcsim.rack",rack),attribute.String("dcsim.node",host)))
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))
	otel.SetTracerProvider(provider); otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	tracer=otel.Tracer(name); return provider.Shutdown
}
func env(k, d string) string { if v:=os.Getenv(k); v!="" {return v}; return d }
func jsonLog(level,msg string,ctx context.Context, extra map[string]any) {
	tid,sid:="",""; if ctx!=nil { sc:=trace.SpanContextFromContext(ctx); if sc.IsValid(){tid=sc.TraceID().String();sid=sc.SpanID().String()} }
	entry:=map[string]any{"timestamp":time.Now().UTC().Format(time.RFC3339Nano),"level":level,"service":"svc2-go","node_id":env("NODE_HOSTNAME","unknown"),"rack_id":env("RACK_ID","unknown"),"trace_id":tid,"span_id":sid,"message":msg}; for k,v:=range extra {entry[k]=v}; b,_:=json.Marshal(entry); log.Print(string(b))
}
func health(w http.ResponseWriter,r *http.Request){ w.Header().Set("Content-Type","application/json");w.Write([]byte(`{"status":"ok","service":"svc2-go"}`)) }
func ordersHandler(w http.ResponseWriter,r *http.Request){
	ctx,span:=tracer.Start(r.Context(),"POST /orders");defer span.End()
	var in struct{SKU string `json:"sku"`; Quantity int `json:"quantity"`}; if json.NewDecoder(http.MaxBytesReader(w,r.Body,1<<20)).Decode(&in)!=nil||strings.TrimSpace(in.SKU)==""||in.Quantity!=1 {http.Error(w,`{"error":"invalid payload; sku and quantity=1 required"}`,http.StatusBadRequest);return}
	base:=env("SVC1_URL","http://10.10.1.11:8081"); req,err:=http.NewRequestWithContext(ctx,http.MethodPost,base+"/inventory/"+in.SKU+"/reserve",nil); if err!=nil {http.Error(w,"invalid sku",400);return}; otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
	resp,err:=client.Do(req);if err!=nil{span.RecordError(err);jsonLog("ERROR","inventory reservation request failed",ctx,map[string]any{"error":err.Error()});http.Error(w,fmt.Sprintf(`{"error":"inventory service unavailable: %v"}`,err),http.StatusServiceUnavailable);return}; defer resp.Body.Close()
	if resp.StatusCode!=http.StatusOK {upstreamStatus:=resp.StatusCode;span.SetAttributes(attribute.Int("upstream.status_code",upstreamStatus));span.RecordError(fmt.Errorf("inventory returned HTTP %d",upstreamStatus));jsonLog("ERROR","inventory reservation rejected",ctx,map[string]any{"upstream_status":upstreamStatus});status:=upstreamStatus;if status>=500 {status=http.StatusBadGateway};http.Error(w,fmt.Sprintf(`{"error":"inventory reservation failed","upstream_status":%d}`,upstreamStatus),status);return}
	id:=fmt.Sprintf("ord-%d",time.Now().UnixNano()); o:=Order{ID:id,SKU:in.SKU,Quantity:1,Status:"reserved"};orders.Store(id,o);w.Header().Set("Content-Type","application/json");w.WriteHeader(http.StatusCreated);json.NewEncoder(w).Encode(o)
}
func orderHandler(w http.ResponseWriter,r *http.Request){ id:=strings.TrimPrefix(r.URL.Path,"/orders/");v,ok:=orders.Load(id);if !ok {http.Error(w,`{"error":"order not found"}`,http.StatusNotFound);return};o:=v.(Order);ctx,span:=tracer.Start(r.Context(),"GET /orders/{id}/inventory");defer span.End();req,_:=http.NewRequestWithContext(ctx,http.MethodGet,env("SVC1_URL","http://10.10.1.11:8081")+"/inventory/"+o.SKU,nil);otel.GetTextMapPropagator().Inject(ctx,propagation.HeaderCarrier(req.Header));resp,err:=client.Do(req);if err!=nil{span.RecordError(err);jsonLog("ERROR","inventory lookup failed",ctx,map[string]any{"error":err.Error()});http.Error(w,"inventory service unavailable",503);return};defer resp.Body.Close();w.Header().Set("Content-Type","application/json");json.NewEncoder(w).Encode(map[string]any{"order":o,"inventory_status":resp.StatusCode}) }
func main(){ log.SetFlags(0);shutdown:=initTelemetry();defer shutdown(context.Background());mux:=http.NewServeMux();mux.HandleFunc("GET /health",health);mux.HandleFunc("POST /orders",ordersHandler);mux.HandleFunc("GET /orders/",orderHandler);srv:=&http.Server{Addr:"0.0.0.0:8082",Handler:otelhttp.NewHandler(mux,"svc2-go",otelhttp.WithMessageEvents(otelhttp.ReadEvents,otelhttp.WriteEvents)),ReadHeaderTimeout:3*time.Second};jsonLog("INFO","order service started",nil,map[string]any{"address":srv.Addr});log.Fatal(srv.ListenAndServe()) }
