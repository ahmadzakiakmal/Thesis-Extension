FROM golang:1.24-alpine AS builder

WORKDIR /src
COPY go.mod main.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/e2e-benchmark .

FROM alpine:3.20
COPY --from=builder /out/e2e-benchmark /usr/local/bin/e2e-benchmark
WORKDIR /app
ENTRYPOINT ["/usr/local/bin/e2e-benchmark"]
