FROM golang:1.24-alpine AS builder

RUN apk add --no-cache git bash make
WORKDIR /app
COPY go.mod ./
COPY . .
RUN go mod tidy && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /app/bin/sharper-node ./cmd/node && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /app/bin/sharper-gateway ./cmd/gateway && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /app/bin/sharper-benchmark ./cmd/benchmark

FROM alpine:3.20
RUN apk add --no-cache bash curl jq
COPY --from=builder /app/bin/sharper-node /usr/local/bin/sharper-node
COPY --from=builder /app/bin/sharper-gateway /usr/local/bin/sharper-gateway
COPY --from=builder /app/bin/sharper-benchmark /usr/local/bin/sharper-benchmark
WORKDIR /app
RUN mkdir -p /app/data /app/configs /app/results
EXPOSE 14000-14100 15000-15100 16000-16100 8081
ENTRYPOINT ["/usr/local/bin/sharper-node"]
