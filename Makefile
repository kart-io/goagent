# Go parameters
# 项目命令使用 go.mod 声明的开发工具链，避免启动器与陈旧 GOROOT 混用。
unexport GOROOT
export GOTOOLCHAIN ?= $(shell sed -n 's/^toolchain //p' go.mod)
GOCMD=go
GOBUILD=$(GOCMD) build
GOCLEAN=$(GOCMD) clean
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod
GOFMT=gofmt
GOPATH=$(shell go env GOPATH)
GOLINT=$(GOPATH)/bin/golangci-lint
GOSEC=$(GOPATH)/bin/gosec
GOVET=$(GOCMD) vet

# 开发工具版本固定，与 CI 一致；升级时同步 .github/workflows/ci.yml 与 pr.yml。
GOLANGCI_LINT_VERSION ?= v2.15.0
GOSEC_VERSION ?= v2.30.0

# TestDockerExecutor 使用的镜像，需含 sh；nightly.yml 同样通过 make test-docker 运行。
DOCKER_TEST_IMAGE ?= alpine:3.21

# Library checks compile packages; run selects one example main package.
EXAMPLE ?= ./examples/execution-scope
COVERAGE_DIR=./coverage
# 串行执行包，避免 FileStore/资源预算测试争用磁盘；包内并发测试照常执行。
TEST_PARALLELISM ?= 1
TEST_TIMEOUT ?= 10m
TEST_FLAGS = -p $(TEST_PARALLELISM) -timeout $(TEST_TIMEOUT) -count=1
COMPAT_ROOT ?= ..
COMPAT_CORE ?= $(CURDIR)
COMPAT_TIMEOUT ?= 5m
COMPAT_OUT ?= $(COVERAGE_DIR)/compatibility-$(shell date -u +%Y%m%dT%H%M%SZ)

# Colors for output
RED=\033[0;31m
GREEN=\033[0;32m
YELLOW=\033[1;33m
NC=\033[0m # No Color

.PHONY: all build build-all build-linux build-windows build-darwin run clean \
	test test-short test-docker test-management test-frameworkbench test-agent-acceptance \
	test-example-slogx test-exposurecheck test-contracts compatibility compatibility-postgres \
	coverage coverage-check coverage-view bench \
	lint lint-fix lint-clean lint-version fmt fmt-check vet check security \
	deps-update mod-tidy mod-download proto mock help version

## help: Display this help message
help:
	@echo "Usage: make [target]"
	@echo ""
	@echo "Available targets:"
	@sed -n 's/^## /  /p' $(MAKEFILE_LIST)

## all: Build and test
all: test build

## build: Compile all library and example packages
build:
	$(GOBUILD) ./...

## build-all: Check compilation for Linux, Windows and macOS
build-all: build-linux build-windows build-darwin

## build-linux: Check compilation for Linux (amd64, arm64)
build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GOBUILD) ./...
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GOBUILD) ./...

## build-windows: Check compilation for Windows (amd64)
build-windows:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GOBUILD) ./...

## build-darwin: Check compilation for macOS (amd64, arm64)
build-darwin:
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GOBUILD) ./...
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GOBUILD) ./...

## run: Run the offline host example (override with EXAMPLE=./examples/...)
run:
	$(GOCMD) run "$(EXAMPLE)"

## test: Run all tests
test:
	@echo "$(YELLOW)Running tests...$(NC)"
	$(GOTEST) $(TEST_FLAGS) -v -race ./...

## test-short: Run short tests
test-short:
	@echo "$(YELLOW)Running short tests...$(NC)"
	$(GOTEST) $(TEST_FLAGS) -v -short ./...

## test-agent-acceptance: 验证验收工具的退出状态、日志与映射核查
test-agent-acceptance:
	python3 -m unittest discover -s scripts -p 'test_verify_agent_acceptance.py' -v

## test-frameworkbench: 验证独立评测模块的依赖与执行契约（不运行计时基准）
test-frameworkbench:
	cd evaluation/frameworkbench && GOWORK=off $(GOTEST) $(TEST_FLAGS) -mod=readonly -race ./...

## test-exposurecheck: 验证传递暴露检查工具（独立模块）及仓库登记表
test-exposurecheck:
	cd scripts/exposurecheck && GOWORK=off $(GOTEST) $(TEST_FLAGS) -mod=readonly ./...

## test-example-slogx: 验证独立模块中的 slogx 日志示例（离线运行，不调用模型）
test-example-slogx:
	cd examples/logging/slogx && GOWORK=off $(GOTEST) $(TEST_FLAGS) -mod=readonly -race ./...

## test-contracts: 验证执行、模型流、恢复、审批、预算与工具公共契约
test-contracts:
	$(GOTEST) $(TEST_FLAGS) -race ./core/... ./llm/... ./builder/... ./workflow/... ./multiagent/... ./tools/... ./execution/...

## compatibility: 使用当前源码验证本地关联仓库（COMPAT_ROOT、COMPAT_CORE、COMPAT_OUT 可覆盖）
compatibility:
	$(GOCMD) run ./scripts/compatcheck -root "$(COMPAT_ROOT)" -core-dir "$(COMPAT_CORE)" -out "$(COMPAT_OUT)" -timeout "$(COMPAT_TIMEOUT)"

## test-management: 验证管理状态机、HTTP 与原生/Graph 适配（无需数据库）
test-management:
	$(GOTEST) $(TEST_FLAGS) -race ./management/...

## compatibility-postgres: 跨仓实库验收，要求专用数据库和容器，关键恢复场景不得跳过
compatibility-postgres: COMPAT_TIMEOUT = 15m
compatibility-postgres:
	$(GOCMD) run ./scripts/compatcheck -root "$(COMPAT_ROOT)" -core-dir "$(COMPAT_CORE)" -out "$(COMPAT_OUT)" -timeout "$(COMPAT_TIMEOUT)" -require-postgres

## test-docker: Run the Docker executor test (needs a running Docker daemon; DOCKER_TEST_IMAGE overrides the image)
test-docker:
	@echo "$(YELLOW)Running Docker executor test with $(DOCKER_TEST_IMAGE)...$(NC)"
	docker pull $(DOCKER_TEST_IMAGE)
	GOAGENT_ENV_DOCKER_IMAGE=$(DOCKER_TEST_IMAGE) $(GOTEST) $(TEST_FLAGS) -v -race -run '^TestDockerExecutor$$' ./harness/env

## coverage: Generate test coverage report
coverage:
	@echo "$(YELLOW)Generating coverage report...$(NC)"
	@mkdir -p $(COVERAGE_DIR)
	$(GOTEST) $(TEST_FLAGS) -v -race -coverprofile=$(COVERAGE_DIR)/coverage.out -covermode=atomic ./...
	$(MAKE) coverage-check PROFILE=$(COVERAGE_DIR)/coverage.out
	$(GOCMD) tool cover -html=$(COVERAGE_DIR)/coverage.out -o $(COVERAGE_DIR)/coverage.html
	@echo "$(GREEN)Coverage report generated at $(COVERAGE_DIR)/coverage.html$(NC)"

## coverage-check: Check an existing profile against scripts/coverage-gates.txt (PROFILE=path, no test run)
coverage-check:
	bash scripts/check_coverage.sh $(or $(PROFILE),$(COVERAGE_DIR)/coverage.out)

## coverage-view: View coverage in browser
coverage-view: coverage
	@echo "$(GREEN)Opening coverage report...$(NC)"
	open $(COVERAGE_DIR)/coverage.html

## bench: Run benchmarks
bench:
	@echo "$(YELLOW)Running benchmarks...$(NC)"
	$(GOTEST) -bench=. -benchmem ./...

## lint: Run linter
lint:
	@echo "$(YELLOW)Running linter...$(NC)"
	@if [ ! -f "$(GOLINT)" ] || [ "$$($(GOLINT) version 2>&1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)" != "$(GOLANGCI_LINT_VERSION:v%=%)" ]; then \
		echo "$(RED)golangci-lint $(GOLANGCI_LINT_VERSION) not found. Installing...$(NC)"; \
		rm -f $(GOLINT); \
		curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/$(GOLANGCI_LINT_VERSION)/install.sh | sh -s -- -b $(GOPATH)/bin $(GOLANGCI_LINT_VERSION); \
	fi
	@echo "$(GREEN)Using golangci-lint from: $(GOLINT)$(NC)"
	$(GOLINT) run ./...

## lint-fix: Run linter with auto-fix
lint-fix:
	@echo "$(YELLOW)Running linter with auto-fix...$(NC)"
	@if [ ! -f "$(GOLINT)" ] || [ "$$($(GOLINT) version 2>&1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)" != "$(GOLANGCI_LINT_VERSION:v%=%)" ]; then \
		echo "$(RED)golangci-lint $(GOLANGCI_LINT_VERSION) not found. Installing...$(NC)"; \
		rm -f $(GOLINT); \
		curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/$(GOLANGCI_LINT_VERSION)/install.sh | sh -s -- -b $(GOPATH)/bin $(GOLANGCI_LINT_VERSION); \
	fi
	$(GOLINT) run --fix ./...

## lint-clean: Clean and reinstall golangci-lint
lint-clean:
	@echo "$(YELLOW)Cleaning golangci-lint...$(NC)"
	rm -f $(GOLINT)
	@echo "$(GREEN)golangci-lint removed. Run 'make lint' to reinstall.$(NC)"

## lint-version: Show golangci-lint version
lint-version:
	@if [ -f "$(GOLINT)" ]; then \
		$(GOLINT) version; \
	else \
		echo "$(RED)golangci-lint not installed$(NC)"; \
	fi

## fmt: Format code with gofmt (the same standard CI enforces with gofmt -l)
fmt:
	@echo "$(YELLOW)Formatting code...$(NC)"
	$(GOFMT) -w .

## fmt-check: Fail if any file is not gofmt-formatted (read-only, same check as CI)
fmt-check:
	@unformatted=$$($(GOFMT) -l .); \
	if [ -n "$$unformatted" ]; then \
		echo "$(RED)Not formatted, run 'make fmt':$(NC)"; echo "$$unformatted"; exit 1; \
	fi

## vet: Run go vet
vet:
	@echo "$(YELLOW)Running go vet...$(NC)"
	$(GOVET) ./...

## check: Read-only checks (fmt-check, vet, lint) with the same standards as CI
check: fmt-check vet lint

## deps-update: Update dependencies
deps-update:
	@echo "$(GREEN)Updating dependencies...$(NC)"
	$(GOGET) -u ./...

## mod-tidy: Tidy and verify module dependencies
mod-tidy:
	@echo "$(GREEN)Tidying module dependencies...$(NC)"
	$(GOMOD) tidy
	$(GOMOD) verify

## mod-download: Download module dependencies
mod-download:
	@echo "$(GREEN)Downloading module dependencies...$(NC)"
	$(GOMOD) download

## clean: Clean build files
clean:
	@echo "$(RED)Cleaning...$(NC)"
	$(GOCLEAN)
	rm -rf $(COVERAGE_DIR)

## proto: Generate protobuf files
proto:
	@echo "$(YELLOW)Generating protobuf files...$(NC)"
	@if [ -d "proto" ]; then \
		protoc --go_out=. --go_opt=paths=source_relative \
			--go-grpc_out=. --go-grpc_opt=paths=source_relative \
			proto/*.proto; \
	else \
		echo "$(YELLOW)No proto directory found$(NC)"; \
	fi

## mock: Generate mocks
mock:
	@echo "$(YELLOW)Generating mocks...$(NC)"
	@if command -v mockgen >/dev/null 2>&1; then \
		go generate ./...; \
	else \
		echo "$(RED)mockgen not found. Install with: go install github.com/golang/mock/mockgen@latest$(NC)"; \
	fi

## security: Run security checks
security:
	@echo "$(YELLOW)Running security checks...$(NC)"
	@# go install 装出的 gosec 自报版本为 dev，因此读二进制里的模块版本。
	@if [ "$$(go version -m $(GOSEC) 2>/dev/null | awk '$$1 == "mod" {print $$3}')" != "$(GOSEC_VERSION)" ]; then \
		echo "$(RED)gosec $(GOSEC_VERSION) not found. Installing...$(NC)"; \
		GOBIN=$(GOPATH)/bin go install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION); \
	fi
	$(GOSEC) ./...

## version: Display the library revision
version:
	@git describe --tags --always --dirty

.DEFAULT_GOAL := help
