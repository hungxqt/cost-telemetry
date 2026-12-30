# Developer tasks for Linux and macOS. CI runs the same commands.
# On Windows, see docs/development.md for the equivalent PowerShell commands.

GO_CMDS      := api worker agent ingest migrate
SQLC_IMAGE   := sqlc/sqlc:1.32.0
GOLANGCI     ?= golangci-lint
TERRAFORM    ?= terraform
TF_MODULES   := infra/modules/cell infra/modules/cell-azure infra/modules/cell-gcp infra/modules/customer-read-role infra/modules/github-oidc infra/modules/state-backend deploy/customer/gcp deploy/customer/remediation/gcp
TF_STACKS    := infra/stacks/cell infra/stacks/cell-azure infra/stacks/cell-gcp infra/stacks/ci-access infra/stacks/state-backend

.PHONY: all fmt fmt-check lint test test-integration build vuln sqlc sqlc-diff \
        web-install web-check tf-check denylist check compose-up compose-down demo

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
	$(TERRAFORM) fmt -check -recursive infra deploy/customer/gcp deploy/customer/remediation/gcp
	@for d in $(TF_MODULES) $(TF_STACKS); do \
	  (cd $$d && $(TERRAFORM) init -backend=false -input=false >/dev/null && $(TERRAFORM) validate) || exit 1; \
	done
	@for d in $(TF_MODULES); do (cd $$d && $(TERRAFORM) test) || exit 1; done

denylist:
	sh scripts/check-denylist.sh

check: fmt-check lint test build sqlc-diff web-check tf-check

# demo builds the images, loads 13 months of synthetic CUR 2.0 into the tenant
# "demo" and adds the demo workflow data (users, chargeback, budget, tickets,
# reports). Open http://localhost:8080 afterwards.
COMPOSE := docker compose
demo:
	$(COMPOSE) up -d --build
	$(COMPOSE) run --rm migrate /usr/local/bin/migrate bootstrap-tenant -id demo -name Demo
	$(COMPOSE) run --rm ingest-worker /usr/local/bin/ingest sample -out /data/exports/sample-cur
	$(COMPOSE) run --rm ingest-worker /usr/local/bin/ingest source add -tenant demo -id sample \
	  -export file:///data/exports/sample-cur -tag-keys user_project,user_environment || true
	# Synthetic Azure and Google Cloud FOCUS sources; also allows them in the tenant's data policy.
	$(COMPOSE) run --rm ingest-worker /usr/local/bin/ingest seed-sources -tenant demo -dir /data/exports
	$(COMPOSE) run --rm ingest-worker /usr/local/bin/ingest run -tenant demo
	$(COMPOSE) run --rm migrate /usr/local/bin/migrate seed-demo -tenant demo

compose-up:
	docker compose up --build

compose-down:
	docker compose down
