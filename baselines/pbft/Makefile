.PHONY: tidy build docker-build setup run stop clean test test-workflow bench-latency bench-concurrency bench-sweep

NODES ?= 4
ITERATIONS ?= 100
CONCURRENCY ?= 100
SWEEP ?= 1,10,25,50,100

tidy:
	go mod tidy

build:
	@mkdir -p ./bin
	CGO_ENABLED=0 go build -o ./bin/pbft-node ./cmd/node
	CGO_ENABLED=0 go build -o ./bin/pbft-gateway ./cmd/gateway
	CGO_ENABLED=0 go build -o ./bin/pbft-benchmark ./cmd/benchmark

docker-build:
	docker build -t pbft-baseline:latest .

setup:
	./scripts/setup-cluster.sh -n $(NODES)

run:
	./scripts/run-docker.sh -n $(NODES)

stop:
	docker compose down -v 2>/dev/null || docker-compose down -v 2>/dev/null || true

clean: stop
	rm -rf ./bin ./data ./configs/cluster.docker.json ./configs/cluster.host.json ./docker-compose.yml

test:
	go test -v -race ./...

test-workflow:
	./scripts/test-workflow.sh

bench-latency: build
	@mkdir -p ./results
	./bin/pbft-benchmark -mode=latency -n=$(ITERATIONS) -nodes=$(NODES) -config=./configs/cluster.host.json -out-dir=./results

bench-concurrency: build
	@mkdir -p ./results
	./bin/pbft-benchmark -mode=concurrency -n=$(ITERATIONS) -concurrency=$(CONCURRENCY) -nodes=$(NODES) -config=./configs/cluster.host.json -out-dir=./results

bench-sweep: build
	@mkdir -p ./results
	./bin/pbft-benchmark -mode=sweep -n=$(ITERATIONS) -sweep=$(SWEEP) -nodes=$(NODES) -config=./configs/cluster.host.json -out-dir=./results
