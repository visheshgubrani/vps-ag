GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION := v1.10.0

BIN := $(CURDIR)/.bin
GOLANGCI_LINT := $(BIN)/golangci-lint
GOVULNCHECK := $(BIN)/govulncheck
DIST_TARGETS := linux/amd64 linux/arm64 darwin/arm64

.PHONY: fmt check check-full lint test test-integration dist tools clean

$(GOLANGCI_LINT):
	GOBIN=$(BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GOVULNCHECK):
	GOBIN=$(BIN) go install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

tools: $(GOLANGCI_LINT) $(GOVULNCHECK)

fmt: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) fmt

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) fmt --diff
	go vet ./...
	go fix -diff ./...
	$(GOLANGCI_LINT) run

test:
	go test -race -short ./...

# Fast check: read-only and offline.
check: lint test

# Integration tests need Docker on Linux. Packages run one at a time, because
# boot recovery removes every kajo-managed container it doesn't know about.
test-integration:
	go test -race -tags integration -count=1 -p 1 -timeout 30m ./...

check-full: check
	go mod tidy -diff
	$(MAKE) test-integration
	$(MAKE) $(GOVULNCHECK)
	$(GOVULNCHECK) ./...
	$(MAKE) dist

dist:
	@mkdir -p dist
	@for t in $(DIST_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		echo "build dist/kajo-$$os-$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -o dist/kajo-$$os-$$arch ./cmd/kajo || exit 1; \
	done

clean:
	rm -rf dist
