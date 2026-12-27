# make check is what CI runs: format, vet, the unit tests (the provider
# through the Terraform CLI against a fake API: they need terraform on PATH),
# the build, and the registry docs and examples up to date. The acceptance
# suite against a real control plane and cell (make acceptance) runs only in
# Open Conduit's own repository.

GO ?= go
TESTFLAGS ?= -race
GO_FILES = $$(find . -name '*.go' -not -path './dist/*')

.PHONY: check fmt fmt-check vet test test-terraform build docs docs-check acceptance clean

check: fmt-check vet test build docs-check

fmt:
	gofmt -w $(GO_FILES)
	terraform fmt -recursive examples

fmt-check:
	@test -z "$$(gofmt -l $(GO_FILES))" || { gofmt -l $(GO_FILES); echo 'run make fmt'; exit 1; }
	terraform fmt -check -recursive examples

vet:
	$(GO) vet ./...

test:
	$(GO) test $(TESTFLAGS) -timeout 10m ./...

# The tests that go through the Terraform CLI, for running them again on
# another Terraform: it changes nothing for the rest.
test-terraform:
	$(GO) test $(TESTFLAGS) -timeout 10m ./internal/provider/...

build:
	$(GO) build -trimpath -o dist/terraform-provider-openconduit .

# The registry's pages, from the schema, templates/ and examples/.
docs:
	$(GO) tool tfplugindocs generate --provider-name openconduit --rendered-provider-name "Open Conduit Cloud"

# Not git status, nor diff without the setting: each can refresh git's whole
# index, which reads files outside docs that the task's hash doesn't cover.
docs-check: docs
	@new=$$(git ls-files --others --exclude-standard -- docs) && test -z "$$new" && \
		git -c diff.autoRefreshIndex=false diff --exit-code -- docs || \
		{ echo "$$new"; echo 'the docs are stale: run make docs and commit them'; exit 1; }

# The acceptance suite, locally: Postgres and a cell in Docker, through
# app-api's harness, which is only in Open Conduit's own repository.
acceptance:
	cd ../app-api && OC_TF_ACC=1 pnpm exec vitest run src/api/terraform.test.ts

clean:
	rm -rf dist
