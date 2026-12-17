# Local development. Variables from .env (see .env.example) are loaded and
# exported, so targets use the same settings as docker compose.
-include .env
export

APP_PORT ?= 8080
TEST_DATABASE_URL ?= postgres://$(POSTGRES_USER):$(POSTGRES_PASSWORD)@localhost:$(POSTGRES_PORT)/$(POSTGRES_DB)?sslmode=disable

.PHONY: help build run run-indexer test test-integration lint migrate migrate-status gen db-up up down logs smoke

help: ## List targets
	@grep -hE '^[a-z-]+:.*## ' $(firstword $(MAKEFILE_LIST)) | awk -F':.*## ' '{printf "  %-18s %s\n", $$1, $$2}'

build: ## Build the server, migrate, admin and indexer binaries into bin/
	go build -o bin/gosync ./cmd/server
	go build -o bin/gosync-migrate ./cmd/migrate
	go build -o bin/gosync-admin ./cmd/admin
	go build -o bin/gosync-indexer ./cmd/indexer

run: db-up migrate ## Run the server locally against the compose database
	go run ./cmd/server

run-indexer: ## Read stored files' text for search, beside `make run` (PDFs need pdftotext)
	go run ./cmd/indexer

test: ## Unit tests (database tests are skipped)
	go test -race ./...

test-integration: db-up ## All tests, including those that need Postgres
	GOSYNC_TEST_DATABASE_URL='$(TEST_DATABASE_URL)' GOSYNC_REQUIRE_TEST_DB=1 go test -race ./...

lint: ## gofmt and go vet
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet ./...

migrate: ## Apply pending migrations to the local database
	go run ./cmd/migrate up

migrate-status: ## Show migration status
	go run ./cmd/migrate status

gen: ## Regenerate internal/api/repository from the models (needs a migrated database)
	go run ./cmd/gen

db-up: ## Start only Postgres
	docker compose up -d --wait postgres

up: ## Build and start Postgres, migrations and the server
	docker compose up -d --build --wait

down: ## Stop the stack (keeps the database volume)
	docker compose down

logs: ## Follow the server's logs
	docker compose logs -f app

smoke: ## Smoke-test a running server (default http://localhost:$APP_PORT)
	scripts/smoke.sh http://localhost:$(APP_PORT)
