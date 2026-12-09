-include .env
export

.PHONY: generate migrate run lint test test-integration

GOLANGCI_LINT_VERSION := v2.12.2

PUSH_GO_PACKAGE := github.com/zhelnovape/template/internal/generated/push/v1;pushv1

generate:
	go tool oapi-codegen -generate types,chi-server -package api -o internal/generated/api/api.gen.go contracts/openapi/trip-service.openapi.yaml
	protoc \
		--plugin=protoc-gen-go="$$(go tool -n protoc-gen-go)" \
		--plugin=protoc-gen-go-grpc="$$(go tool -n protoc-gen-go-grpc)" \
		--go_out=internal/generated --go_opt=paths=source_relative \
		--go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative \
		-I contracts/proto \
		contracts/proto/trip/v1/trip_service.proto
	protoc \
		--plugin=protoc-gen-go="$$(go tool -n protoc-gen-go)" \
		--plugin=protoc-gen-go-grpc="$$(go tool -n protoc-gen-go-grpc)" \
		--go_out=internal/generated --go_opt=paths=source_relative \
		"--go_opt=Mpush/v1/push.proto=$(PUSH_GO_PACKAGE)" \
		--go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative \
		"--go-grpc_opt=Mpush/v1/push.proto=$(PUSH_GO_PACKAGE)" \
		-I contracts/proto \
		contracts/proto/push/v1/push.proto
	go generate ./...

migrate:
	goose -dir migrations postgres "$(DATABASE_URL)" up

run:
	go run ./cmd/service

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

test:
	go test -race -count=1 ./...
	go test -race -count=1 -coverprofile=coverage.out ./internal/domain/... ./internal/usecase/...
	go tool cover -func=coverage.out | tail -n 1

test-integration:
	go test -race -count=1 -tags=integration ./internal/repository/... ./internal/consumer/...
