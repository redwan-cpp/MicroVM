# Makefile: the project's buttons. Type `make` (or `make help`) to list them.
#
# A Makefile is a list of named jobs ("targets"). `make build` runs the
# commands under `build:`. Each `## text` comment becomes the help line.

MODULE  := github.com/redwan-cpp/MicroVM

# The release gate's values (make review CANDIDATE=... AMOUNT=...) reach
# the driver only through the environment, never pasted into a command.
# But Make itself expands $(...) in a command-line value when it exports
# it, so a value with a dollar sign is refused here, before anything runs.
ifneq (,$(findstring $$,$(value CANDIDATE)$(value AMOUNT)))
$(error CANDIDATE and AMOUNT must not contain a dollar sign)
endif

# Which build is this? Taken from git, then stamped into the programs
# (see internal/version/version.go).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT)

# Developer tools are pinned to exact versions, so everyone (and CI) gets
# the same results. The version is part of the file name, so changing the
# pin here installs the new version automatically.
#
# buf turns the .proto files in proto/ into Go code, with the help of two
# plugins: protoc-gen-go (the messages) and protoc-gen-go-grpc (the gRPC
# client and server). Keep PROTOC_GEN_GO_VERSION equal to the
# google.golang.org/protobuf version in go.mod.
GOLANGCI_LINT_VERSION      := v2.15.0
BUF_VERSION                := v1.75.0
PROTOC_GEN_GO_VERSION      := v1.36.12
PROTOC_GEN_GO_GRPC_VERSION := v1.6.2

TOOLS_BIN          := $(CURDIR)/bin/tools
GOLANGCI_LINT      := $(TOOLS_BIN)/golangci-lint-$(GOLANGCI_LINT_VERSION)
BUF                := $(TOOLS_BIN)/buf-$(BUF_VERSION)
PROTOC_GEN_GO      := $(TOOLS_BIN)/protoc-gen-go-$(PROTOC_GEN_GO_VERSION)
PROTOC_GEN_GO_GRPC := $(TOOLS_BIN)/protoc-gen-go-grpc-$(PROTOC_GEN_GO_GRPC_VERSION)
TOOLS              := $(GOLANGCI_LINT) $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC)

# Where the generated Go code goes (see buf.gen.yaml). It is committed, so
# a plain `go build` works without any of these tools.
GEN_DIR := internal/gen

.DEFAULT_GOAL := help
.PHONY: help build test lint breaking fmt generate generate-check tools firecracker guest snapshots boot demo demo1 demo-ui e2e e2e-jailer bench clean review review-demo release review-page review-test

help: ## Show this list
	@grep -E '^[a-zA-Z0-9_-]+:.*## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*## "}; {printf "  make %-15s %s\n", $$1, $$2}'

build: ## Build sandboxd, sandboxctl and sandbox-agent into bin/
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

test: ## Run the unit tests (with the race detector)
	go test -race -count=1 ./...

# `-tags e2e` also checks test/e2e, which only builds with that tag (it
# needs KVM, so it never runs in CI, but it must still compile), and
# `-tags 'e2e jailer'` adds the jailer test (it needs root as well).
lint: $(GOLANGCI_LINT) $(BUF) ## Check the code for mistakes and style problems
	$(BUF) lint
	@$(MAKE) --no-print-directory breaking
	go vet ./...
	go vet -tags e2e ./...
	go vet -tags 'e2e jailer' ./...
	$(GOLANGCI_LINT) run ./...

# Once a version of the API (such as agent/v1) is on main, no change may
# break code generated from it: buf compares proto/ here with proto/ on
# origin/main (the rules are in buf.yaml). CI fetches origin/main first.
# Until main has a .proto file there is nothing to compare, so the check
# says so and passes.
BREAKING_AGAINST := origin/main

breaking: $(BUF) ## Fail if proto/ breaks compatibility with origin/main (part of lint)
	@if git ls-tree -r --name-only $(BREAKING_AGAINST) -- proto 2>/dev/null | grep -q '\.proto$$'; then \
		echo "buf breaking --against '.git#branch=$(BREAKING_AGAINST)'"; \
		$(BUF) breaking --against '.git#branch=$(BREAKING_AGAINST)'; \
	else \
		echo "buf breaking: skipped, $(BREAKING_AGAINST) has no .proto files (or is missing: git fetch origin main)"; \
	fi

fmt: $(GOLANGCI_LINT) ## Auto-format all Go code
	$(GOLANGCI_LINT) fmt ./...

# buf.gen.yaml names the plugins without versions ("protoc-gen-go"). So we
# put version-free links to the pinned files in a fresh temporary folder,
# put that folder first on PATH for this one command, and delete the links
# and the folder afterwards.
generate: $(BUF) $(PROTOC_GEN_GO) $(PROTOC_GEN_GO_GRPC) ## Regenerate the Go code from proto/
	@plugins="$$(mktemp -d)" || exit 1; \
	ln -s $(PROTOC_GEN_GO) "$$plugins/protoc-gen-go" && \
	ln -s $(PROTOC_GEN_GO_GRPC) "$$plugins/protoc-gen-go-grpc" && \
	echo "buf generate" && PATH="$$plugins:$$PATH" $(BUF) generate; \
	status=$$?; \
	rm -f "$$plugins/protoc-gen-go" "$$plugins/protoc-gen-go-grpc"; rmdir "$$plugins"; \
	exit $$status

# CI runs this: if someone edits a .proto file but forgets `make generate`,
# the committed Go code no longer matches and this fails. `git status`
# also catches new files that were never committed.
generate-check: generate ## Fail if the committed generated code is out of date
	@git diff --exit-code -- $(GEN_DIR) && \
	test -z "$$(git status --porcelain -- $(GEN_DIR))" || \
	{ git status --short -- $(GEN_DIR); \
	  echo "error: generated code is out of date; run make generate and commit the result" >&2; \
	  exit 1; }

tools: $(TOOLS) ## Install the pinned developer tools into bin/tools

# Each tool is built from source by `go install` at the pinned version, then
# renamed to include that version.
$(GOLANGCI_LINT):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv $(TOOLS_BIN)/golangci-lint $@

$(BUF):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
	mv $(TOOLS_BIN)/buf $@

$(PROTOC_GEN_GO):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)
	mv $(TOOLS_BIN)/protoc-gen-go $@

$(PROTOC_GEN_GO_GRPC):
	@mkdir -p $(TOOLS_BIN)
	GOBIN=$(TOOLS_BIN) go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)
	mv $(TOOLS_BIN)/protoc-gen-go-grpc $@

firecracker: ## Download the pinned Firecracker + jailer (fingerprint-checked)
	./scripts/fetch-firecracker.sh

# The root disk contains bin/sandbox-agent, so build it first.
guest: build ## Download the guest kernel and build the guest root disk (no sudo)
	./guest/fetch-kernel.sh
	./guest/build-rootfs.sh

# One base snapshot per size class, in the state folder (guest/out/state,
# or $MICROVM_STATE_DIR). Each build cold-boots a VM, so it needs KVM.
snapshots: guest ## Build the base snapshots (small, medium) into guest/out/state (needs KVM)
	./bin/sandboxd build-snapshots

boot: ## Boot one microVM by hand through Firecracker's API, then destroy it
	./scripts/boot-vm.sh

demo: ## Live demo, step by step (press Enter between steps)
	./scripts/demo.sh

# Demo 1 builds what it needs itself (make build, make snapshots), as you.
# scripts/demo1.sh --jailer runs it in jailer mode: only the daemon runs
# with sudo.
demo1: ## Demo 1: three clones at once through sandboxd, step by step (rootless; see scripts/demo1.sh --jailer)
	./scripts/demo1.sh

# The demo page (sandboxctl ui) in a browser: it builds as you, starts
# sandboxd, serves the page on 127.0.0.1:8090 and prints its address;
# Ctrl-C stops both. ARGS='--jailer' runs only the daemon with sudo;
# ARGS='--record FILE' records the session (sandboxctl ui export makes
# one HTML file of it).
demo-ui: ## The demo page in a browser, rootless (ARGS='--jailer', ARGS='--record FILE')
	./scripts/demo-ui.sh $(ARGS)

# They need KVM and the guest image, so they never run in GitHub CI (CI only
# checks that they compile, through `make lint`).
# Each test builds the snapshot it needs in its own state folder under
# guest/out/, so `make snapshots` is not needed first.
e2e: guest ## Boot and restore real microVMs and test the agent inside them (needs KVM)
	go test -tags e2e -count=1 -v ./test/e2e/...

# Jailer mode needs root, and nothing is ever built as root. So the tests are
# compiled into one binary as you, against the snapshots `make snapshots`
# built as you, and only that binary runs with sudo: one clone restored in
# jailer mode, then Demo 1 (three clones at once) through a jailer-mode
# daemon inside the test binary. As root they create only jail folders in
# guest/out/state/jail/ and cgroups, and remove both; the audit log they
# add to stays yours.
e2e-jailer: snapshots ## Test jailer mode on real microVMs: builds as you, then runs one test binary with sudo
	go test -c -tags 'e2e jailer' -o bin/e2e-jailer.test ./test/e2e
	sudo bin/e2e-jailer.test -test.run Jailer -test.v

bench: ## Speed benchmarks (not built yet: week 10)
	@echo "bench: skipped, nothing to run yet (arrives in week 10)"

# The release gate (research/release_gate.py, week 4e): one review of a
# billing candidate in a fresh microVM, then a decision. CANDIDATE and
# AMOUNT reach the driver only through the shell's environment
# ("$$CANDIDATE"), never as text in the command. Make turns a failed
# command's exit code into its own status 2 (it prints "Error 1"), so
# automation should call python3 research/release_gate.py directly:
# 0 ELIGIBLE, 1 BLOCK, 2 REVIEW, 64 usage error, 130 cancelled.
review: ## One review: make review CANDIDATE=debug AMOUNT=75 (original, debug, fixed or stalled)
	@test -n "$$CANDIDATE" || { echo "make review: CANDIDATE is required: original, debug, fixed or stalled" >&2; exit 64; }
	@python3 research/release_gate.py --candidate="$$CANDIDATE" --amount="$${AMOUNT:-75}"

review-demo: ## The release gate's walkthrough: all four candidates with scripted advice (AMOUNT=75)
	@python3 research/release_gate.py --amount="$${AMOUNT:-75}"

release: ## Review, then the simulated release step: make release CANDIDATE=fixed AMOUNT=75 (deploys nothing)
	@test -n "$$CANDIDATE" || { echo "make release: CANDIDATE is required: original, debug, fixed or stalled" >&2; exit 64; }
	@python3 research/release_gate.py --candidate="$$CANDIDATE" --amount="$${AMOUNT:-75}" --release

review-page: ## The release gate's comparison page from saved reports (AMOUNT=75; no sandbox)
	@python3 research/release_gate.py --page --amount="$${AMOUNT:-75}"

review-test: ## The release gate's offline tests (MICROVM_LIVE=1 adds the live ones)
	python3 -m unittest discover -s research/tests -t research

clean: ## Delete everything `make` built
	rm -rf bin
