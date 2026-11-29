# Craterium panel. Run `make help` for the targets.
#
# Sibling repos are expected next to this one (override if they live elsewhere):
#   ../API      Craterium API      (Go)     :8080
#   ../Website  craterium.app      (Astro)  :4321
# This repo:
#   panel (Go)                              :8420
#   web UI dev server (Vite)                :5173

API_DIR     ?= ../API
WEBSITE_DIR ?= ../Website
VERSION     ?= dev
DEV_DIR     ?= .dev

ifeq ($(OS),Windows_NT)
EXE := .exe
endif

BIN     := bin/craterium$(EXE)
LDFLAGS := -s -w -X main.version=$(VERSION)
DIST    := internal/webui/dist

.DEFAULT_GOAL := help
.PHONY: help dev craterium creterium dev-fresh dev-onboarding dev-panel dev-panel-onboarding dev-ui dev-all api website \
        web web-deps build run test vet fmt check notices docker icons clean

help: ## show this help
	@grep -hE '^[a-z -]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  \033[1m%-22s\033[0m %s\n", $$1, $$2}'

# ---- development ----

dev: web-deps ## panel (:8420) + UI dev server (:5173), signed in as dev / craterium-dev
	@echo "Open http://localhost:5173/api/v1/dev/login (user dev, password craterium-dev)"
	@$(MAKE) --no-print-directory -j2 dev-panel dev-ui

craterium creterium: dev ## alias for dev

dev-fresh: ## dev, but wipe the dev database first (to test onboarding use: make dev-onboarding)
	rm -rf $(DEV_DIR)/data
	@$(MAKE) --no-print-directory dev

dev-onboarding: web-deps ## fresh panel without the dev user, to click through onboarding
	rm -rf $(DEV_DIR)/onboarding
	@$(MAKE) --no-print-directory -j2 dev-ui dev-panel-onboarding

dev-panel:
	CRATERIUM_DATA_DIR=$(DEV_DIR)/data go run ./cmd/craterium -config $(DEV_DIR)/config.toml -dev

dev-panel-onboarding:
	CRATERIUM_DATA_DIR=$(DEV_DIR)/onboarding CRATERIUM_AUTH_EXTRA_ORIGINS=http://localhost:5173 \
		go run ./cmd/craterium -config $(DEV_DIR)/onboarding/config.toml

dev-ui:
	cd web && npm run dev

dev-all: web-deps ## website + API + panel + UI together; the panel uses the local API
	@CRATERIUM_CRATERIUM_API_URL=http://localhost:8080 $(MAKE) --no-print-directory -j4 website api dev-ui dev-panel

api: ## run the Craterium API from $(API_DIR) on :8080
	$(MAKE) -C $(API_DIR) run

website: ## run the website from $(WEBSITE_DIR) on :4321
	cd $(WEBSITE_DIR) && npm install --no-audit --no-fund && npm run dev

# ---- build ----

web-deps:
	@test -f web/icons/svg/sprite-mono.svg || (echo "icons submodule missing: run 'make icons'" && exit 1)
	@test -d web/node_modules || (cd web && npm ci --no-audit --no-fund)

web: web-deps ## build the UI and copy it into the Go embed folder
	cd web && npm run build
	find $(DIST) -mindepth 1 ! -name .gitkeep -exec rm -rf {} +
	cp -r web/build/. $(DIST)/

build: web ## single binary with the UI inside: bin/craterium
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN) ./cmd/craterium

run: build ## build, then run with ./config.toml and ./data
	./$(BIN)

icons: ## fetch the Craterium/icons submodule
	git submodule update --init web/icons

# ---- quality ----

test: ## Go tests
	go test -cover ./...

vet:
	go vet ./...

fmt: ## format Go and web code
	gofmt -s -w cmd internal pkg

check: vet test web-deps ## vet, Go tests, third-party notices up to date, svelte-check
	go run ./tools/notices -check
	cd web && npm run check

notices: web-deps ## regenerate THIRD_PARTY_NOTICES.txt (fails on licenses not compatible with AGPL-3.0)
	go run ./tools/notices

docker: ## local image craterium:latest
	docker build --build-arg VERSION=$(VERSION) -t craterium:latest .

clean:
	rm -rf bin dist web/build web/.svelte-kit
	find $(DIST) -mindepth 1 ! -name .gitkeep -exec rm -rf {} +
