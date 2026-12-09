FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY main.go sel.go ./
RUN CGO_ENABLED=0 go build -o sim-daemon .

FROM golang:1.26-alpine AS agent-builder
WORKDIR /agent
COPY telemetry-agent/go.mod telemetry-agent/go.sum ./
RUN go mod download
COPY telemetry-agent/ ./
RUN CGO_ENABLED=0 go build -o /telemetry-agent .

FROM alpine:3.20
RUN apk add --no-cache stress-ng curl
WORKDIR /app

COPY --from=builder /app/sim-daemon /app/sim-daemon
COPY --from=prom/node-exporter:latest /bin/node_exporter /usr/local/bin/node_exporter
COPY --from=otel/opentelemetry-collector-contrib:0.166.0 /otelcol-contrib /usr/local/bin/otelcol-contrib
COPY --from=agent-builder /telemetry-agent /usr/local/bin/telemetry-agent

COPY entrypoint.sh /app/entrypoint.sh
# Xử lý lỗi xuống dòng CRLF nếu tạo file trên Windows
RUN sed -i 's/\r$//' /app/entrypoint.sh && chmod +x /app/entrypoint.sh

EXPOSE 9100 9101 4317 4318
ENTRYPOINT ["/app/entrypoint.sh"]