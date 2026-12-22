# Developer tasks. Tool versions (oapi-codegen, sqlc, golangci-lint, govulncheck, gotestsum) are pinned in
# tools/go.mod and run with `go tool`, so nothing needs installing beyond Go and Docker.
TOOL := go tool -modfile=tools/go.mod

.PHONY: build test test-integration test-all lint lint-fix generate generate-api generate-db \
	contracts-lint contracts-build run cover vuln

build: ## Compile every package and the server binary
	go build ./...
	go build -o bin/server ./cmd/server

test: ## Unit tests
	go test -race ./...

test-integration: ## Integration tests (Docker required: Postgres, Valkey and OpenFGA containers)
	go test -race -tags integration -count=1 ./test/integration/...

test-all: test test-integration

cover: ## Unit + integration tests: coverage.out (generated code excluded) and JUnit results (junit.xml)
	$(TOOL) gotestsum --junitfile junit.xml --format standard-quiet -- -race -tags integration -count=1 \
		-coverpkg=$$(go list ./internal/... | grep -v /internal/gen/ | paste -sd, -) \
		-coverprofile=coverage.out ./...

lint: ## Static analysis
	$(TOOL) golangci-lint run ./...

lint-fix: ## Static analysis with auto-fix and formatting
	$(TOOL) golangci-lint fmt ./...
	$(TOOL) golangci-lint run --fix ./...

vuln: ## Known vulnerabilities in the code the server calls (Go vulnerability database)
	$(TOOL) govulncheck ./...

generate: generate-api generate-db ## Regenerate all generated code

generate-api: ## Regenerate internal/gen/api from api/openapi/todo.yaml
	$(TOOL) oapi-codegen -config oapi-codegen.yaml api/openapi/todo.yaml

generate-db: ## Regenerate internal/gen/db from db/migrations + db/queries
	$(TOOL) sqlc generate

contracts-lint: ## Lint the OpenAPI contracts (Docker)
	./contracts/lint.sh

contracts-build: ## Bundle contracts/ into api/openapi/todo.yaml (Docker)
	./contracts/build.sh

run: ## Run the server locally (start dependencies first; see README)
	go run ./cmd/server
