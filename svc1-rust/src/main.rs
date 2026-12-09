use axum::{http::HeaderMap, extract::Request, middleware::Next, response::Response};
use opentelemetry::{global, propagation::Extractor, trace::TraceContextExt};
use tracing::{Instrument};
use tracing_opentelemetry::OpenTelemetrySpanExt;

struct HeaderExtractor<'a>(&'a HeaderMap);
impl Extractor for HeaderExtractor<'_> {
    fn get(&self, key: &str) -> Option<&str> { self.0.get(key).and_then(|v| v.to_str().ok()) }
    fn keys(&self) -> Vec<&str> { self.0.keys().map(|k| k.as_str()).collect() }
}

async fn trace_context(request: Request, next: Next) -> Response {
    let parent = global::get_text_map_propagator(|p| p.extract(&HeaderExtractor(request.headers())));
    let trace_id = parent.span().span_context().trace_id().to_string();
    let span = tracing::info_span!("http.request", service = "svc1-rust", node_id = %env::var("NODE_HOSTNAME").unwrap_or_else(|_| "unknown".into()), rack_id = %env::var("RACK_ID").unwrap_or_else(|_| "unknown".into()), trace_id = %trace_id, method = %request.method(), path = %request.uri().path());
    span.set_parent(parent);
    next.run(request).instrument(span).await
}

use axum::{extract::{Path, State}, http::StatusCode, response::IntoResponse, routing::get, Json, Router};
use opentelemetry::KeyValue;
use opentelemetry_otlp::{SpanExporter, WithExportConfig};
use opentelemetry::trace::TracerProvider as _;
use opentelemetry_sdk::{propagation::TraceContextPropagator, runtime::Tokio, trace::TracerProvider, Resource};
use redis::AsyncCommands;
use serde::Serialize;
use std::{env, time::Duration};
use tracing::{error, info, instrument};
use tracing_subscriber::prelude::*;

#[derive(Clone)]
struct App { client: redis::Client }
#[derive(Serialize)]
struct ErrorBody { error: String }

fn init_telemetry() {
    let name = "svc1-rust";
    let host = env::var("NODE_HOSTNAME").unwrap_or_else(|_| "unknown".into());
    let rack = env::var("RACK_ID").unwrap_or_else(|_| "unknown".into());
    global::set_text_map_propagator(TraceContextPropagator::new());
    let exporter = SpanExporter::builder().with_tonic()
        .with_endpoint(env::var("OTEL_EXPORTER_OTLP_ENDPOINT").unwrap_or_else(|_| "http://otel-gateway:4317".into())).build();
    if let Ok(exporter) = exporter {
        let resource = Resource::new(vec![
            KeyValue::new("service.name", name),
            KeyValue::new("host.name", host.clone()),
            KeyValue::new("dcsim.rack", rack),
            KeyValue::new("dcsim.node", host),
        ]);
        let provider = TracerProvider::builder().with_batch_exporter(exporter, Tokio).with_resource(resource).build();
        global::set_tracer_provider(provider.clone());
        let tracer = provider.tracer(name);
        tracing_subscriber::registry().with(tracing_subscriber::fmt::layer().json().with_current_span(true).with_span_list(true)).with(tracing_opentelemetry::layer().with_tracer(tracer)).init();
    } else {
        tracing_subscriber::registry().with(tracing_subscriber::fmt::layer().json().with_current_span(true).with_span_list(true)).init();
    }
}

#[instrument]
async fn health() -> impl IntoResponse { (StatusCode::OK, Json(serde_json::json!({"status":"ok","service":"svc1-rust"}))) }

#[instrument(skip(state), fields(sku = %sku))]
async fn get_inventory(State(state): State<App>, Path(sku): Path<String>) -> impl IntoResponse {
    match stock(&state, &sku, false).await {
        Ok(count) => (StatusCode::OK, Json(serde_json::json!({"sku":sku,"stock":count}))).into_response(),
        Err(e) => { error!(error=%e, "Redis inventory read failed"); (StatusCode::SERVICE_UNAVAILABLE, Json(ErrorBody{error:format!("redis unavailable: {e}")})).into_response() }
    }
}

#[instrument(skip(state), fields(sku = %sku))]
async fn reserve(State(state): State<App>, Path(sku): Path<String>) -> impl IntoResponse {
    let mut con = match tokio::time::timeout(Duration::from_secs(2), state.client.get_multiplexed_async_connection()).await {
        Ok(Ok(c)) => c,
        Ok(Err(e)) => { error!(error=%e, "Redis connection failed"); return (StatusCode::SERVICE_UNAVAILABLE, Json(ErrorBody{error:format!("redis unavailable: {e}")})).into_response(); },
        Err(e) => { error!(error=%e, "Redis connection timed out"); return (StatusCode::SERVICE_UNAVAILABLE, Json(ErrorBody{error:"redis connection timed out".into()})).into_response(); }
    };
    let script = redis::Script::new("local n=redis.call('GET',KEYS[1]); if not n then n=ARGV[1]; redis.call('SET',KEYS[1],n) end; if tonumber(n)<=0 then return -1 end; return redis.call('DECR',KEYS[1])");
    let result: redis::RedisResult<i64> = script.key(format!("stock:{sku}")).arg(env::var("DEFAULT_STOCK").ok().and_then(|v|v.parse::<i64>().ok()).unwrap_or(20)).invoke_async(&mut con).await;
    match result {
        Ok(-1) => (StatusCode::CONFLICT, Json(ErrorBody{error:"out of stock".into()})).into_response(),
        Ok(count) => (StatusCode::OK, Json(serde_json::json!({"sku":sku,"reserved":true,"remaining":count}))).into_response(),
        Err(e) => { error!(error=%e, "Redis reservation failed"); (StatusCode::SERVICE_UNAVAILABLE, Json(ErrorBody{error:format!("redis unavailable: {e}")})).into_response() }
    }
}

async fn stock(state: &App, sku: &str, _seed: bool) -> redis::RedisResult<i64> {
    let mut con = tokio::time::timeout(Duration::from_secs(2), state.client.get_multiplexed_async_connection()).await.map_err(|_| redis::RedisError::from((redis::ErrorKind::IoError, "Redis connection timed out")))??;
    let key = format!("stock:{sku}");
    let value: Option<i64> = con.get(&key).await?;
    if let Some(n) = value { return Ok(n); }
    let initial = env::var("DEFAULT_STOCK").ok().and_then(|v|v.parse().ok()).unwrap_or(20);
    let _: () = redis::cmd("SET").arg(key).arg(initial).arg("NX").query_async(&mut con).await?;
    let n: i64 = con.get(format!("stock:{sku}")).await?;
    Ok(n)
}

#[tokio::main]
async fn main() {
    init_telemetry();
    let addr = env::var("LISTEN_ADDR").unwrap_or_else(|_| "0.0.0.0:8081".into());
    let redis_addr = env::var("REDIS_ADDR").unwrap_or_else(|_| "redis://127.0.0.1:6379/".into());
    let client = redis::Client::open(redis_addr).expect("invalid REDIS_ADDR");
    let app = Router::new().route("/health", get(health)).route("/inventory/:sku", get(get_inventory)).route("/inventory/:sku/reserve", axum::routing::post(reserve)).with_state(App{client}).layer(axum::middleware::from_fn(trace_context));
    let listener = tokio::net::TcpListener::bind(&addr).await.expect("bind failed");
    info!(listen_addr=%addr, "inventory service started");
    axum::serve(listener, app).await.expect("server failed");

}
