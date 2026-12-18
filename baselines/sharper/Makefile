.PHONY: tidy build docker-build setup run stop clean test test-workflow bench-latency bench-concurrency bench-sweep bench-ratio

SHARDS ?= 2
NODES_PER_SHARD ?= 4
ITERATIONS ?= 100
CONCURRENCY ?= 100
SWEEP ?= 1,10,25,50,100
RATIOS ?= 0.0,0.05,0.15,0.30

tidy:
	go mod tidy

build:
	@mkdir -p ./bin
	CGO_ENABLED=0 go build -o ./bin/sharper-node ./cmd/node
	CGO_ENABLED=0 go build -o ./bin/sharper-gateway ./cmd/gateway
	CGO_ENABLED=0 go build -o ./bin/sharper-benchmark ./cmd/benchmark

docker-build:
	docker build -t sharper-baseline:latest .

setup:
	bash ./scripts/setup-cluster.sh -s $(SHARDS) -n $(NODES_PER_SHARD)

run:
	bash ./scripts/run-docker.sh -s $(SHARDS) -n $(NODES_PER_SHARD)

stop:
	bash ./scripts/stop-local.sh
	@if [ -f ./docker-compose.yml ]; then docker compose down 2>/dev/null || docker-compose down 2>/dev/null || true; fi

clean:
	bash ./scripts/stop-local.sh
	rm -rf ./bin ./data ./configs/cluster.docker.json ./configs/cluster.host.json ./docker-compose.yml

test:
	go test -v -race ./...

test-workflow:
	bash ./scripts/test-workflow.sh

bench-latency: build
	@mkdir -p ./results
	./bin/sharper-benchmark -mode=latency -n=$(ITERATIONS) -shards=$(SHARDS) -nodes-per-shard=$(NODES_PER_SHARD) -out-dir=./results

bench-concurrency: build
	@mkdir -p ./results
	./bin/sharper-benchmark -mode=concurrency -n=$(ITERATIONS) -concurrency=$(CONCURRENCY) -shards=$(SHARDS) -nodes-per-shard=$(NODES_PER_SHARD) -out-dir=./results

bench-sweep: build
	@mkdir -p ./results
	./bin/sharper-benchmark -mode=sweep -n=$(ITERATIONS) -sweep=$(SWEEP) -shards=$(SHARDS) -nodes-per-shard=$(NODES_PER_SHARD) -out-dir=./results

bench-ratio: build
	@mkdir -p ./results
	./bin/sharper-benchmark -mode=ratio-sweep -n=$(ITERATIONS) -ratios=$(RATIOS) -concurrency=$(CONCURRENCY) -shards=$(SHARDS) -nodes-per-shard=$(NODES_PER_SHARD) -out-dir=./results
