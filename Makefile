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
