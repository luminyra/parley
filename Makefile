GO ?= go
# Packages tested at once, such as 4 on a busy machine. Empty is Go's default.
GO_TEST_P ?=
# Browser tests to run, a go test -run expression. Empty runs all of them.
BROWSER_TESTS ?=

# The modules build against published versions, as in CI. Only the images use
# the workspace.
export GOWORK := off

.DEFAULT_GOAL := help
.PHONY: help fmt fmt-check tidy vet fix test integration check browser react android build image

help: ## List the available targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-12s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format Go source files
	gofmt -w api cmd internal sdk/go test

fmt-check: ## Verify Go source formatting
	@files="$$(gofmt -l api cmd internal sdk/go test)" || exit 1; \
	test -z "$$files" || { echo "Run gofmt on:"; echo "$$files"; exit 1; }

tidy: ## Verify module metadata
	@status=0; for dir in . api sdk/go; do \
		(cd "$$dir" && $(GO) mod tidy -diff) || status=1; \
	done; exit $$status

vet: ## Run Go static analysis
	$(GO) vet ./...
	cd api && $(GO) vet ./...
	cd sdk/go && $(GO) vet ./...

fix: ## Fail if go fix would change a file in any module (the CI gate)
	@status=0; for dir in . api sdk/go; do \
		out=$$(cd "$$dir" && $(GO) fix -diff ./...) || status=1; \
		if [ -n "$$out" ]; then printf '%s\n' "$$out"; status=1; fi; \
	done; exit $$status

test: ## Run unit tests with the race detector
	$(GO) test -race -count=1 $(addprefix -p ,$(GO_TEST_P)) ./cmd/... ./internal/...
	cd sdk/go && $(GO) test -race -count=1 ./...

integration: ## Run all Go tests against a disposable PostgreSQL (needs Docker)
	./test/integration.sh $(addprefix -p ,$(GO_TEST_P))

check: fmt-check tidy vet fix test integration ## Run the repository checks

browser: ## Run the media tests in Chromium (needs Docker, PARLEY_TEST_CHROME names the browser)
	./test/native/run.sh $(if $(BROWSER_TESTS),-run '$(BROWSER_TESTS)')

react: ## Check, test and build the React client
	cd sdk/react && pnpm install --frozen-lockfile && pnpm typecheck && pnpm test && pnpm build

android: ## Test, lint and build the Android client
	cd sdk/kotlin && gradle :core:jvmTest :voice:testDebugUnitTest lintDebug :app:assembleDebug

build: ## Build bin/parley and bin/parley-rtc
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/ ./cmd/parley ./cmd/parley-rtc

image: ## Build the parley and parley-rtc images from the workspace root, using go.work
	docker build --build-arg GOPROXY="$$($(GO) env GOPROXY)" -f Dockerfile --target parley -t parley:dev ..
	docker build --build-arg GOPROXY="$$($(GO) env GOPROXY)" -f Dockerfile --target parley-rtc -t parley-rtc:dev ..
