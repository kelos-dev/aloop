REGISTRY ?= ghcr.io/kelos-dev
VERSION ?= latest
GOARCH ?= $(shell go env GOARCH)
IMAGE_PLATFORMS ?= linux/$(GOARCH)
PUSH ?= false

SAMPLE := examples/personal
AGORA_MODULE := github.com/kelos-dev/agora
BINARY ?= bin/aloop
TEST_FLAGS ?=
comma := ,

.PHONY: build demo build-artifact-mcp build-agora verify test test-e2e image

build: ## Build the personal agent sample.
	CGO_ENABLED=0 go -C $(SAMPLE) build -o "$(abspath $(BINARY))" .

demo: ## Process a synthetic email locally without account credentials.
	go -C $(SAMPLE) run ./demo

build-artifact-mcp: ## Build the optional stdio publisher for Linux Sessions.
	CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -o bin/aloop-artifact-mcp ./cmd/aloop-artifact-mcp

build-agora: ## Build the Agora server and CLI, defaulting to the sample's client revision.
	@set -e; dir="$(AGORA_DIR)"; \
	if [ -z "$$dir" ]; then \
		go -C $(SAMPLE) mod download $(AGORA_MODULE); \
		dir=$$(go -C $(SAMPLE) list -m -f '{{.Dir}}' $(AGORA_MODULE)); \
	fi; \
	$(MAKE) -C "$$dir" build \
		BINDIR="$(abspath bin)" CLI_BINARY=agora-linux-$(GOARCH) SERVER_BINARY=agora-server-linux-$(GOARCH)

verify: ## Check formatting, module files, and Go diagnostics.
	@set -e; files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "Run gofmt on:"; echo "$$files"; exit 1; fi
	go mod tidy -diff
	go -C $(SAMPLE) mod tidy -diff
	go vet ./...
	go -C $(SAMPLE) vet ./...

test: ## Run unit and component tests.
	go test $(TEST_FLAGS) ./...
	go -C $(SAMPLE) test $(TEST_FLAGS) -skip '^TestE2E' ./...

test-e2e: ## Run end-to-end scenarios using local fixtures.
	go -C $(SAMPLE) test $(TEST_FLAGS) -count=1 -v -run '^TestE2E' . ./internal/personal

# Resolve AGORA_REF outside both Aloop modules to leave their checksums untouched.
image: ## Build and load the container image, or publish it with PUSH=true.
	@set -e; dir=; \
	if [ -n "$(AGORA_REF)" ]; then \
		module=$$(go -C / list -m -f '{{.Path}}@{{.Version}}' "$(AGORA_MODULE)@$(AGORA_REF)"); \
		echo "Building $$module"; \
		go -C / mod download "$$module"; \
		dir=$$(go -C / list -m -f '{{.Dir}}' "$$module"); \
		test -n "$$dir"; \
	fi; \
	for platform in $(subst $(comma), ,$(IMAGE_PLATFORMS)); do \
		arch=$${platform#linux/}; \
		$(MAKE) build build-agora GOOS=linux GOARCH=$$arch BINARY=bin/aloop-linux-$$arch AGORA_DIR="$$dir"; \
	done
	docker buildx build --platform "$(IMAGE_PLATFORMS)" \
		$(if $(filter true,$(PUSH)),--push,--load) \
		-t "$(REGISTRY)/aloop:$(VERSION)" -f $(SAMPLE)/Dockerfile bin
