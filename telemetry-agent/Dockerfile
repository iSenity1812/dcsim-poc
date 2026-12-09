FROM golang:1.26 AS build
WORKDIR /src
COPY telemetry-agent/go.mod telemetry-agent/go.sum ./
RUN go mod download
COPY telemetry-agent/ ./
RUN CGO_ENABLED=0 go build -o /telemetry-agent .

FROM otel/opentelemetry-collector-contrib:0.166.0 AS collector
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /telemetry-agent /usr/local/bin/telemetry-agent
COPY --from=collector /otelcol-contrib /usr/local/bin/otelcol-contrib
ENTRYPOINT ["/usr/local/bin/telemetry-agent"]
CMD ["run"]
