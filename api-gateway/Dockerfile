FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY go.mod go.sum main.go ./
RUN go mod download && CGO_ENABLED=0 go build -o api-gateway .
FROM alpine:3.20
WORKDIR /app
COPY --from=builder /app/api-gateway .
EXPOSE 8080
ENTRYPOINT ["./api-gateway"]
