# Docker by default. With podman: make test COMPOSE="podman compose"
COMPOSE ?= docker compose
TEST_DATABASE_URL ?= postgres://app:app@127.0.0.1:5433/ordersync?sslmode=disable
TEST_ERP_URL ?= http://127.0.0.1:8081

.PHONY: up down test

up:
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down -v

# Integration tests use their own databases, and reset the mock ERP.
test:
	$(COMPOSE) up -d --build --wait postgres mock-erp
	REQUIRE_INTEGRATION=1 TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_ERP_URL="$(TEST_ERP_URL)" \
		go test -race -count=1 ./...

# The previous release, whose workers keep running while the schema changes.
OLD_REF ?= f5c5110
TEST_ENV = REQUIRE_INTEGRATION=1 \
	TEST_DATABASE_URL='postgres://app:app@127.0.0.1:5433/ordersync?sslmode=disable' \
	TEST_ERP_URL=http://127.0.0.1:8081

.PHONY: migrate-under-load
migrate-under-load:
	$(COMPOSE) up -d --build --wait postgres mock-erp
	old=$$(mktemp -d) && trap 'rm -rf "$$old"' EXIT && \
	git archive $(OLD_REF) | tar -x -C "$$old" && \
	(cd "$$old" && go build -o worker ./cmd/worker) && \
	$(TEST_ENV) MIGRATE_UNDER_LOAD=1 OLD_WORKER_BINARY="$$old/worker" \
		go test -count=1 -v -run MigrateUnderLoad ./internal/e2e

# The plan of the claim query on a large table, kept in docs/.
.PHONY: explain
explain:
	$(COMPOSE) up -d --wait postgres
	$(TEST_ENV) EXPLAIN_OUT='$(CURDIR)/docs/explain-claim.txt' \
		go test -count=1 -run ExplainClaim ./internal/adapter/postgres

# Static checks and tests for the infrastructure. No AWS account needed.
.PHONY: tofu-check
tofu-check:
	./infra/check-guardrails.sh
	cd infra && tofu fmt -check -recursive && tofu init -backend=false -input=false && tofu validate && tofu test

# The alert rules, tried on made-up incidents. With a local promtool:
#   make alert-check PROMTOOL=promtool
PROMTOOL ?= $(COMPOSE) run --rm --no-deps -w /etc/prometheus --entrypoint promtool prometheus
.PHONY: alert-check
alert-check:
	cd ops/prometheus && $(PROMTOOL) check config prometheus.yml && $(PROMTOOL) test rules rules_test.yml

# Break the running stack on purpose, under a steady stream of orders, and check
# that no order is lost or booked twice. See GAMEDAY.md. About 16 minutes; a
# short one: make chaos BASELINE=10s OUTAGE=30s
BASELINE ?= 2m
OUTAGE ?= 10m
.PHONY: chaos
chaos:
	$(COMPOSE) up -d --build --wait
	COMPOSE="$(COMPOSE)" TEST_DATABASE_URL="$(TEST_DATABASE_URL)" \
		go run ./ops/chaos -baseline $(BASELINE) -outage $(OUTAGE)
