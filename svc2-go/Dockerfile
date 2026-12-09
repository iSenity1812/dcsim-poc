FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum main.go ./
RUN go mod download && CGO_ENABLED=0 go build -o svc2-go .

FROM alpine:3.20
WORKDIR /app
COPY --from=builder /app/svc2-go .
ENTRYPOINT ["./svc2-go"]