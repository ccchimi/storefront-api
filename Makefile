.PHONY: up demo build test race cover vet fmt docker

export TEST_DATABASE_URL ?= postgres://storefront:development-only@127.0.0.1:5433/storefront?sslmode=disable

up:
	docker compose up -d --build

demo:
	go run ./cmd/demo

build:
	go build -o bin/storefront ./cmd/storefront

test:
	go test ./...

race:
	go test -race ./...

# Same measurement as CI: code exercised from any package's tests counts.
cover:
	rm -rf coverage && mkdir coverage
	go test -cover -coverpkg=./internal/... ./... -args -test.gocoverdir="$(CURDIR)/coverage"
	go tool covdata textfmt -i=coverage -o coverage.out
	go tool cover -func=coverage.out

vet:
	go vet ./...

fmt:
	gofmt -w .

docker:
	docker build -t storefront-api .
