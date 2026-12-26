.PHONY: build test test-short lint vet fmt clean install hooks mutation mutation-dry refresh-openapi refresh-openapi-server generate e2e llms release-smoke

STRAIT_SERVER ?= http://localhost:8080
STRAIT_REPO ?= ../strait
OPENAPI_SPEC := internal/spec/openapi.json
OPENAPI_SOURCE := apps/docs/api-reference/openapi.json

BINARY := strait
VERSION ?= 0.2.0-dev
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -ldflags "-X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)"
GREMLINS_VERSION ?= v0.6.0
GREMLINS := go run github.com/go-gremlins/gremlins/cmd/gremlins@$(GREMLINS_VERSION)
MUTATION_REPORT ?= bin/gremlins-report.json
MUTATION_ARGS ?=

build:
	go build $(LDFLAGS) -o bin/$(BINARY) ./cmd/strait

install:
	go install $(LDFLAGS) ./cmd/strait

test:
	go test -race -count=1 ./...

test-short:
	go test -short -count=1 ./...

mutation:
	mkdir -p $(dir $(MUTATION_REPORT))
	$(GREMLINS) unleash --output $(MUTATION_REPORT) $(MUTATION_ARGS)

mutation-dry:
	mkdir -p $(dir $(MUTATION_REPORT))
	$(GREMLINS) unleash --dry-run --output $(MUTATION_REPORT) $(MUTATION_ARGS)

lint:
	golangci-lint run --build-tags e2e ./...

vet:
	go vet ./...

fmt:
	gofmt -w .
	goimports -w .

clean:
	rm -rf bin/ dist/

tidy:
	go mod tidy

check: vet lint test

# generate rebuilds the typed client in internal/api/gen from $(OPENAPI_SPEC):
# internal/api/lower lowers the OpenAPI 3.1 file to 3.0, then oapi-codegen (a Go
# tool of this module) writes internal/api/gen/api.gen.go. Check the result in.
generate:
	go run ./tools/genapi

# refresh-openapi copies the server's OpenAPI file from a strait checkout
# (STRAIT_REPO, default ../strait, on the master branch) into the CLI and
# regenerates the client. The file is the contract: commit both changes together.
refresh-openapi:
	cp "$(STRAIT_REPO)/$(OPENAPI_SOURCE)" "$(OPENAPI_SPEC)"
	@echo "updated $(OPENAPI_SPEC) from $(STRAIT_REPO)"
	$(MAKE) generate

# refresh-openapi-server does the same from a running server's
# /reference/openapi.json (STRAIT_SERVER).
refresh-openapi-server:
	curl -fsS "$(STRAIT_SERVER)/reference/openapi.json" -o "$(OPENAPI_SPEC)"
	@echo "updated $(OPENAPI_SPEC) from $(STRAIT_SERVER)"
	$(MAKE) generate

# e2e runs the end-to-end suite against real Docker and a Strait server built from
# source. It needs Docker, git and network access; see e2e/localstack_test.go.
e2e:
	go test -tags=e2e -count=1 -timeout 45m ./e2e/ -run TestE2E

hooks:
	lefthook install

# llms rebuilds docs/llms-full.txt from the docs pages (in docs/docs.json order) and
# cmd/strait/guide.md. Run it after changing either.
llms:
	go run ./tools/llmsfull

# release-smoke checks a published release: make release-smoke VERSION=0.2.1. It verifies every
# checksum, runs each binary this machine can run (qemu-user and wine on Linux, Rosetta on a Mac), and on
# a Mac checks that `brew install strait-dev/tap/strait` resolves to the cask of VERSION.
release-smoke:
	e2e/release_smoke.sh $(VERSION)
