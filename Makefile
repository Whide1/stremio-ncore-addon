# Local development and Docker shortcuts. Run `make help` for the list.
#
# Settings (override on the command line, e.g. `make up DOWNLOADS_HOST_DIR=./downloads-go`):
#   DOWNLOADS_HOST_DIR  host folder compose mounts as downloads (default: .env, then ./downloads)
#   DEV_ADDON_DIR      database and downloads folder for `make dev-server`
#   DEV_CLIENT_URL      Vite dev server the Go server forwards pages to

DEV_ADDON_DIR  ?= ./addon-dev
DEV_CLIENT_URL ?= http://localhost:5173

# The server image runs as the distroless nonroot user.
SERVER_UID := 65532

# The downloads folder compose will mount, resolved like compose does:
# the command line or environment, then .env, then ./downloads.
# DOWNLOADS_HOST_DIR is deliberately not set here: an exported default would
# override the value in .env for compose too.
DOWNLOADS_DIR_SH = dir="$${DOWNLOADS_HOST_DIR:-$$( (set -a; . ./.env 2>/dev/null; echo "$${DOWNLOADS_HOST_DIR:-./downloads}") )}"

.DEFAULT_GOAL := help
.PHONY: help env up down logs ps downloads-dir install dev dev-server dev-client test check

help: ## List the targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

env:
	@test -f .env || { echo "No .env: copy .env.example to .env and set NCORE_USERNAME and NCORE_PASSWORD."; exit 1; }

# --- Docker ---------------------------------------------------------------

downloads-dir: ## Create the downloads folder owned by the server user (uses sudo)
	@$(DOWNLOADS_DIR_SH); set -x; mkdir -p "$$dir" && sudo chown $(SERVER_UID):$(SERVER_UID) "$$dir"

up: env ## Build and start the server and client containers
	@$(DOWNLOADS_DIR_SH); \
	if [ ! -d "$$dir" ] || [ "$$(stat -c %u "$$dir")" != "$(SERVER_UID)" ]; then \
		echo "$$dir must exist and belong to uid $(SERVER_UID). Run: make downloads-dir (or pick another folder with DOWNLOADS_HOST_DIR=...)"; \
		exit 1; \
	fi
	docker compose up -d --build
	@echo "Running at http://localhost:3000 (HTTPS on 3443)."

down: ## Stop and remove the containers (the data volume is kept)
	docker compose down

logs: ## Follow the server log
	docker compose logs -f server

ps: ## Show the containers
	docker compose ps

# --- Development ----------------------------------------------------------

install: ## Install the client dependencies
	cd client && pnpm install

dev: ## Run the Go server and the Vite dev server together (Ctrl-C stops both)
	@$(MAKE) --no-print-directory -j2 dev-server dev-client

dev-server: env ## Run the Go server with .env, forwarding pages to Vite
	set -a && . ./.env && set +a && cd server && \
		ADDON_DIR=$(DEV_ADDON_DIR) CLIENT_URL=$(DEV_CLIENT_URL) go run .

dev-client: ## Run the Vite dev server (hot reload)
	cd client && pnpm dev

# --- Checks ---------------------------------------------------------------

test: ## Run the Go and client tests
	cd server && go test -race ./...
	cd client && pnpm test

check: ## Format, vet and lint checks for both halves
	cd server && test -z "$$(gofmt -l .)" && go vet ./...
	cd client && pnpm check
