MODULES := ./core/... ./enterprise/... ./tools/boundarycheck/...

.PHONY: copilot-bridge cli all boundary vet unit integration lock-recovery core-standalone test e2e localstack-up localstack-down keys up down postgres-up postgres-down postgres-test
all: boundary vet test

boundary:
	go run ./tools/boundarycheck .

vet:
	go vet $(MODULES)
	test -z "$$(gofmt -l core enterprise tools)"

unit:
	go test -race -count=1 $(MODULES)

integration:
	go test -race -count=1 -tags integration $(MODULES)

lock-recovery:
	go test -race -count=1 -tags lockrecovery ./core/pkg/lock/... ./core/pkg/lease/... ./core/pkg/tfapply/... ./core/pkg/preflight/...

# Core must build and pass with no workspace, i.e. no access to enterprise.
core-standalone:
	cd core && GOWORK=off go test -race -count=1 ./...

test: unit integration lock-recovery core-standalone

# ---- End-to-end flow against LocalStack (docker) ------------------------------
COMPOSE := docker compose -f deploy/localstack/docker-compose.yml
LOCALSTACK ?= http://localhost:4566

localstack-up:
	$(COMPOSE) up -d --wait localstack

localstack-down:
	$(COMPOSE) down -v

# Needs terraform, opa and git on PATH and LocalStack at $(LOCALSTACK).
e2e:
	OPRELEASE_E2E_LOCALSTACK=$(LOCALSTACK) go test -count=1 -timeout 15m -tags e2e -v ./core/e2e/...

# ---- Database connector against a local PostgreSQL (docker) -------------------
PG_COMPOSE := docker compose -f deploy/postgres/docker-compose.yml

postgres-up:
	$(PG_COMPOSE) up -d --wait

postgres-down:
	$(PG_COMPOSE) down -v

postgres-test: postgres-up
	go test -race -count=1 -tags postgres ./core/pkg/connectors/...

# Local-only policy signing key for the docker stack. The container runs as a
# non-root user, so the key is made readable (do not do this with real keys).
keys:
	mkdir -p deploy/localstack/keys
	test -f deploy/localstack/keys/policy.key || go run ./core/cmd/opsrelease keygen --out deploy/localstack/keys/policy
	chmod 0644 deploy/localstack/keys/policy.key

up: keys
	test -f deploy/localstack/.env || cp deploy/localstack/.env.example deploy/localstack/.env
	$(COMPOSE) up -d --build --wait

down:
	$(COMPOSE) down

# ---- Command line for Windows, macOS and Linux --------------------------------
cli:
	scripts/build-cli.sh

# ---- GitHub Copilot bridge (separate module: keeps the SDK out of core) -------
copilot-bridge:
	cd bridges/copilot && GOWORK=off go test ./... && GOWORK=off go build -o ../../bin/copilot-bridge .
