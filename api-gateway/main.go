package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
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
func env(k,d string)string{if x:=os.Getenv(k);x!=""{return x};return d}
func setup()func(context.Context)error{name:="api-gateway";host,rack:=env("NODE_HOSTNAME","unknown"),env("RACK_ID","unknown");ex,e:=otlptracehttp.New(context.Background(),otlptracehttp.WithEndpointURL(env("OTEL_EXPORTER_OTLP_ENDPOINT","http://otel-gateway:4318")));if e!=nil{log.Printf("OTLP exporter init failed: %v",e);return func(context.Context)error{return nil}};res,_:=resource.New(context.Background(),resource.WithAttributes(attribute.String("service.name",name),attribute.String("host.name",host),attribute.String("dcsim.rack",rack),attribute.String("dcsim.node",host)));p:=sdktrace.NewTracerProvider(sdktrace.WithBatcher(ex),sdktrace.WithResource(res));otel.SetTracerProvider(p);otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{},propagation.Baggage{}));return p.Shutdown}
func logJSON(r *http.Request,status int){sc:=trace.SpanContextFromContext(r.Context());tid,sid:="","";if sc.IsValid(){tid=sc.TraceID().String();sid=sc.SpanID().String()};level:="INFO";if status>=500{level="ERROR"};b,_:=json.Marshal(map[string]any{"timestamp":time.Now().UTC().Format(time.RFC3339Nano),"level":level,"service":"api-gateway","node_id":env("NODE_HOSTNAME","unknown"),"rack_id":env("RACK_ID","unknown"),"trace_id":tid,"span_id":sid,"message":"HTTP request completed","method":r.Method,"path":r.URL.Path,"status":status});log.Print(string(b))}
type recorder struct{http.ResponseWriter;status int}
func(w *recorder)WriteHeader(s int){w.status=s;w.ResponseWriter.WriteHeader(s)}
func proxy(target string,strip string)http.Handler{u,_:=url.Parse(target);p:=httputil.NewSingleHostReverseProxy(u);p.Transport=otelhttp.NewTransport(http.DefaultTransport);if strip!=""{original:=p.Director;p.Director=func(r *http.Request){original(r);r.URL.Path=strings.TrimPrefix(r.URL.Path,strip);if r.URL.Path==""{r.URL.Path="/"}}};p.ErrorHandler=func(w http.ResponseWriter,r *http.Request,e error){trace.SpanFromContext(r.Context()).RecordError(e);http.Error(w,"upstream unavailable",http.StatusBadGateway)};return p}
func main(){log.SetFlags(0);shutdown:=setup();defer shutdown(context.Background());mux:=http.NewServeMux();mux.Handle("/api/orders",proxy(env("ORDERS_URL","http://localhost:8082"),"/api"));mux.Handle("/api/orders/",proxy(env("ORDERS_URL","http://localhost:8082"),"/api"));mux.Handle("/api/inventory",proxy(env("INVENTORY_URL","http://10.10.1.11:8081"),"/api"));mux.Handle("/api/inventory/",proxy(env("INVENTORY_URL","http://10.10.1.11:8081"),"/api"));mux.HandleFunc("GET /health",func(w http.ResponseWriter,r *http.Request){w.Write([]byte(`{"status":"ok","service":"api-gateway"}`))});h:=otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){rec:=&recorder{ResponseWriter:w,status:200};mux.ServeHTTP(rec,r);logJSON(r,rec.status)}),"api-gateway");srv:=&http.Server{Addr:"0.0.0.0:8080",Handler:h,ReadHeaderTimeout:3*time.Second};log.Fatal(srv.ListenAndServe())}
