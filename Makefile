include .env.example
-include .env
export
export GOOSE_DBSTRING := $(DATABASE_URL)

GOLANGCI_LINT ?= $(shell go env GOPATH)/bin/golangci-lint

.PHONY: run generate generate-mocks generate-proto test test-integration lint migrate migrate-up migrate-down migrate-status require-env
migrate: migrate-up

require-env:
	@test -f .env || { echo "Run tripgoctl connect to create .env" >&2; exit 1; }

run: require-env
	go run ./cmd/trip-service

generate: generate-mocks generate-proto
	mkdir -p internal/generated
	go tool oapi-codegen \
		-generate types,chi-server \
		-package api \
		-o internal/generated/api.gen.go \
		contracts/openapi/trip-service.openapi.yaml

generate-proto:
	mkdir -p internal/generated
	protoc -I contracts/proto \
	  --plugin=protoc-gen-go="$(CURDIR)/scripts/protoc-gen-go" \
	  --plugin=protoc-gen-go-grpc="$(CURDIR)/scripts/protoc-gen-go-grpc" \
	  --go_out=internal/generated --go_opt=paths=source_relative \
	  --go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative \
	  --go_opt=Mpush/v1/push.proto=github.com/sashabeketov/avito-go-labworks/internal/generated/push/v1 \
	  --go-grpc_opt=Mpush/v1/push.proto=github.com/sashabeketov/avito-go-labworks/internal/generated/push/v1 \
	  contracts/proto/trip/v1/trip_service.proto contracts/proto/push/v1/push.proto

generate-mocks:
	go generate ./internal/usecase/trip/... ./internal/http/trip/... ./internal/usecase/position/... ./internal/http/position/...
	go generate ./internal/worker/positions/...
	go generate ./internal/grpc/trip/... ./internal/consumer/... ./internal/infra/kafka/... ./internal/infra/cache/...

test:
	go test -race ./...
	@coverage_file=$$(mktemp); \
		trap 'rm -f "$$coverage_file"' EXIT; \
		go test -race -coverprofile="$$coverage_file" ./internal/domain/... ./internal/usecase/... && \
		go tool cover -func="$$coverage_file" | awk '/^total:/ { print "domain + usecase total coverage:", $$NF }'

test-integration: require-env migrate-up
	go test -race -tags=integration -count=2 ./internal/repository/trip/... ./internal/repository/position/... ./internal/container/...

lint:
	$(GOLANGCI_LINT) run ./...

migrate-up: require-env
	go tool goose -dir migrations up

migrate-down: require-env
	go tool goose -dir migrations down

migrate-status: require-env
	go tool goose -dir migrations status
