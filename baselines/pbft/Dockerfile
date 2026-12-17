FROM golang:1.24-alpine AS builder

RUN apk add --no-cache git bash make

WORKDIR /app
COPY . .

RUN go mod tidy && \
    CGO_ENABLED=0 go build -o /app/bin/pbft-node ./cmd/node && \
    CGO_ENABLED=0 go build -o /app/bin/pbft-gateway ./cmd/gateway && \
    CGO_ENABLED=0 go build -o /app/bin/pbft-benchmark ./cmd/benchmark

FROM alpine:3.20

RUN apk add --no-cache bash curl jq

COPY --from=builder /app/bin/pbft-node /usr/local/bin/pbft-node
COPY --from=builder /app/bin/pbft-gateway /usr/local/bin/pbft-gateway
COPY --from=builder /app/bin/pbft-benchmark /usr/local/bin/pbft-benchmark

WORKDIR /app
RUN mkdir -p /app/data /app/configs /app/results

EXPOSE 11000-11020 12000-12020 13000-13020 8080

ENTRYPOINT ["/usr/local/bin/pbft-node"]
