# Developer tasks for Linux and macOS. CI runs the same commands.
# On Windows, see docs/development.md for the equivalent PowerShell commands.

GO_CMDS      := api worker agent ingest migrate
SQLC_IMAGE   := sqlc/sqlc:1.32.0
GOLANGCI     ?= golangci-lint
TERRAFORM    ?= terraform
TF_MODULES   := infra/modules/cell infra/modules/github-oidc infra/modules/state-backend
TF_STACKS    := infra/stacks/cell infra/stacks/ci-access infra/stacks/state-backend

.PHONY: all fmt fmt-check lint test test-integration build vuln sqlc sqlc-diff \
        web-install web-check tf-check denylist check compose-up compose-down

all: check

fmt:
	gofmt -w ./cmd ./internal
	$(TERRAFORM) fmt -recursive infra

fmt-check:
	@test -z "$$(gofmt -l ./cmd ./internal)" || (gofmt -l ./cmd ./internal; exit 1)

lint:
	$(GOLANGCI) run ./...

test:
	go test -race ./...

test-integration:
	go test -race -tags=integration ./...

build:
	@for c in $(GO_CMDS); do CGO_ENABLED=0 go build -trimpath -o bin/$$c ./cmd/$$c || exit 1; done

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

sqlc:
	docker run --rm -v "$(CURDIR):/src" -w /src $(SQLC_IMAGE) generate

sqlc-diff:
	docker run --rm -v "$(CURDIR):/src" -w /src $(SQLC_IMAGE) diff

web-install:
	cd web && npm ci

web-check:
	cd web && npm run gen:api && npm run lint && npm run typecheck && npm test && npm run build

tf-check:
	$(TERRAFORM) fmt -check -recursive infra
	@for d in $(TF_MODULES) $(TF_STACKS); do \
	  (cd $$d && $(TERRAFORM) init -backend=false -input=false >/dev/null && $(TERRAFORM) validate) || exit 1; \
	done
	@for d in $(TF_MODULES); do (cd $$d && $(TERRAFORM) test) || exit 1; done

denylist:
	sh scripts/check-denylist.sh

check: fmt-check lint test build sqlc-diff web-check tf-check

compose-up:
	docker compose up --build

compose-down:
	docker compose down
