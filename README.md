# dcsim workload testbed

## Start and observe traffic

```sh
docker compose up -d --build
docker compose ps
# Confirm the k6 process is issuing requests
docker logs -f k6-loadgen
# Smoke-test the public gateway
curl -i http://localhost:8080/api/inventory/sku-1001
curl -i -H 'Content-Type: application/json' -d '{"sku":"sku-1001","quantity":1}' http://localhost:8080/api/orders
```

The k6 stress profile runs for 10 minutes, ramping to 50 VUs while mixing inventory reads and order reservations. Prometheus is at http://localhost:9090 and Grafana at http://localhost:3000 (admin/admin123). The collector currently exports OTLP metrics to Prometheus and emits collected traces/logs through its debug exporter; no Tempo or Loki backend is configured.

## Cascading Redis fault

```sh
docker stop node01-db
# These order attempts should return 503 and report correlated errors in service stdout.
curl -i -H 'Content-Type: application/json' -d '{"sku":"fault-test","quantity":1}' http://localhost:8080/api/orders
docker logs --since 2m api-gateway
docker logs --since 2m node02-svc2-go
docker logs --since 2m node01-svc1-rust
# Collector debug output includes exported spans; inspect for failed requests and shared trace IDs.
docker logs --since 2m otel-gateway
docker start node01-db
```
