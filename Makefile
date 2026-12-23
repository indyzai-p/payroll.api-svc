COMPOSE ?= podman compose
INFRA_DIR ?= $(firstword $(wildcard ../../indyzai.infra ../indyzai.infra) ../../indyzai.infra)
DBSVC_DIR ?= $(firstword $(wildcard ../../indyzai.db-svc ../indyzai.db-svc) ../../indyzai.db-svc)
-include $(INFRA_DIR)/.env
-include $(DBSVC_DIR)/.env
-include .env
PAYROLL_DB ?= mysql
export PAYROLL_DB DBSVC_PAYROLL_TOKEN PAYROLL_ENCRYPTION_KEYS PAYROLL_ENCRYPTION_ACTIVE_KEY_ID PAYROLL_AMQP_PASSWORD GATEWAY_DOMAIN

.PHONY: setup dbsvc up down logs ps test build
# Creates .env with a new encryption key, once. Losing the key makes stored workspaces unreadable.
setup:
	@test -f .env || (umask 077 && printf 'PAYROLL_ENCRYPTION_KEYS={"local-1":"%s"}\nPAYROLL_ENCRYPTION_ACTIVE_KEY_ID=local-1\n' "$$(openssl rand -base64 32)" > .env)
# Shared stack and db-svc for the chosen database, which creates the payroll schema.
# `make up` (MySQL), `make up PAYROLL_DB=postgres`, `make up PAYROLL_DB=oracle`.
dbsvc:
	$(MAKE) -C $(DBSVC_DIR) up PROFILES=$(filter-out postgres,$(PAYROLL_DB))
# A second make run, so that the keys and credentials created above are read.
up: setup dbsvc
	$(MAKE) start
.PHONY: start
start:
	$(COMPOSE) up -d --build --force-recreate
down:
	$(COMPOSE) down
logs:
	$(COMPOSE) logs --tail 100 api
ps:
	podman ps -a --filter name='^payroll-api$$' --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
test:
	go test ./...
build:
	go build ./cmd/...
