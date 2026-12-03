# Copyright (c) 2026 Sudosy Labs. All rights reserved.
# SPDX-License-Identifier: AGPL-3.0-only

.PHONY: dev-settings-tool dev-apply-local dev-apply-cluster dev-tools dev-doctor dev-secrets dev-directories dev-server-env dev-state dev-seed webapp-build webapp-build-debug run run-server run-webapp debug-ready debug-server debug-server-dap debug-server-headless debug-test profile-test profile-open trace-test trace-open dev-up dev-down dev-reset dev-logs cluster-up run-cluster run-haserver cluster-down cluster-logs cluster-diagnostics cluster-smoke metrics-urls

dev-tools: ## Validate the host development toolchain.
	@"$(ROOT_DIR)/build/scripts/check-tools" "$(GO)" "$(NPM)" "$(DOCKER)" "$(JQ)" "$(CURL)"

dev-doctor: ## Diagnose the expected local stack without changing it.
	@"$(ROOT_DIR)/build/scripts/dev-doctor" \
		"$(ROOT_DIR)/build/scripts/check-tools" "$(GO)" "$(NPM)" "$(DOCKER)" "$(JQ)" "$(CURL)" \
		"$(PROCTOR_COMPOSE_PROJECT_NAME)" "http://127.0.0.1:$(PROCTOR_SERVER_PORT)" \
		"http://127.0.0.1:$(PROCTOR_MAILPIT_HTTP_PORT)" "http://127.0.0.1:$(PROCTOR_MINIO_PORT)" \
		"http://127.0.0.1:$(PROCTOR_PROMETHEUS_PORT)" "http://127.0.0.1:$(PROCTOR_GRAFANA_PORT)" \
		"http://127.0.0.1:$(PROCTOR_LOKI_PORT)" "http://127.0.0.1:$(PROCTOR_OTEL_HEALTH_PORT)" \
		"$(DEV_SERVER_ENV_FILE)" "$(WEBAPP_DIR)/dist/webapp-build.json"

dev-secrets:
	@"$(ROOT_DIR)/build/scripts/dev-secrets" "$(DEV_SECRETS_DIR)" "$(ROOT_DIR)/build/dev/metrics-openssl.cnf"

dev-directories:
	@mkdir -p "$(DEV_CONFIG_DIR)" "$(DEV_LOG_DIR)/local" "$(DEV_LOG_DIR)/node-a" "$(DEV_LOG_DIR)/node-b" "$(DEV_LOG_DIR)/node-c" "$(DEV_DIR)/otel" "$(DEV_DIR)/observability" "$(DEV_DIR)/prometheus"
	@"$(ROOT_DIR)/build/scripts/dev-observability-targets" "$(DEV_DIR)/observability" "$(PROCTOR_METRICS_PORT)" 8067

dev-server-env: dev-secrets dev-directories
	@PROCTOR_DATABASE='postgres://proctor:proctor@127.0.0.1:$(PROCTOR_POSTGRES_PORT)/proctor?sslmode=disable' \
		"$(ROOT_DIR)/build/scripts/dev-server-env" "$(DEV_ENV_FILE)" "$(DEV_SERVER_ENV_FILE)"

DEV_SETTINGS_BINARY := $(DEV_DIR)/bin/proctor-settings

dev-settings-tool:
	@mkdir -p "$(DEV_DIR)/bin"
	@$(GO) build $(GOFLAGS) -o "$(DEV_SETTINGS_BINARY)" ./server/cmd/proctor

dev-apply-local: dev-settings-tool
	@JQ_COMMAND='$(JQ)' $(DEV_SERVER_ENV) "$(ROOT_DIR)/build/scripts/dev-settings" "$(DEV_SETTINGS_BINARY)" local \
		"$(DEV_SECRETS_DIR)" '127.0.0.1:$(PROCTOR_SERVER_PORT)' '$(PROCTOR_SERVER_PUBLIC_URL)' "$(WEBAPP_DIR)/dist" \
		'127.0.0.1:$(PROCTOR_REDIS_PORT)' '127.0.0.1:$(PROCTOR_MINIO_PORT)' '127.0.0.1:$(PROCTOR_MAILPIT_SMTP_PORT)' \
		'0.0.0.0:$(PROCTOR_METRICS_PORT)' "$(DEV_METRICS_CERT_FILE)" "$(DEV_METRICS_KEY_FILE)" \
		'http://127.0.0.1:$(PROCTOR_OTEL_OTLP_HTTP_PORT)/v1/traces' "$(DEV_LOG_DIR)/local/server.log"

dev-apply-cluster: dev-settings-tool
	@JQ_COMMAND='$(JQ)' $(DEV_SERVER_ENV) "$(ROOT_DIR)/build/scripts/dev-settings" "$(DEV_SETTINGS_BINARY)" cluster \
		"$(DEV_SECRETS_DIR)" '0.0.0.0:8065' 'http://localhost:$(PROCTOR_CLUSTER_HTTP_PORT)' /opt/proctor/webapp/dist \
		redis:6379 minio:9000 mailpit:1025 '0.0.0.0:8067' /run/proctor-dev/metrics-certificate.pem \
		/run/proctor-dev/metrics-private-key.pem http://otel-collector:4318/v1/traces ''

dev-state: dev-server-env

dev-seed: dev-tools dev-state ## Create, resume, or verify the synthetic desktop-development dataset.
	$(GO) run $(GOFLAGS) ./server/cmd/ptool dev seed \
		--state-dir "$(DEV_SEED_DIR)" --bootstrap-secret-file "$(DEV_SECRETS_DIR)/bootstrap-secret" \
		--server "$(PROCTOR_SERVER_PUBLIC_URL)" --mailpit "http://127.0.0.1:$(PROCTOR_MAILPIT_HTTP_PORT)" \
		--profile "$(DEV_SEED_PROFILE)" --seed "$(DEV_SEED)" $(if $(filter true,$(DEV_SEED_REFRESH)),--refresh-sittings,)

webapp-build: webapp-install ## Compile the hosted webapp with matching build identity.
	cd "$(WEBAPP_DIR)" && PROCTOR_BUILD_VERSION='$(VERSION)' PROCTOR_BUILD_COMMIT='$(COMMIT)' $(NPM) run build

webapp-build-debug: webapp-install ## Compile the hosted webapp with the Go server's debugger-default identity.
	cd "$(WEBAPP_DIR)" && PROCTOR_BUILD_VERSION='dev' PROCTOR_BUILD_COMMIT='unknown' $(NPM) run build

dev-up: dev-tools dev-state ## Start and health-wait for persistent dependencies and observability.
	@$(DEV_COMPOSE) up --detach --wait postgres redis minio mailpit
	@$(DEV_COMPOSE) run --rm minio-init
	+@$(MAKE) dev-apply-local
	@PROCTOR_PROMETHEUS_TARGETS_FILE=single-node-targets.json $(DEV_COMPOSE) up --detach --no-deps --force-recreate --wait prometheus grafana loki jaeger otel-collector
	@CURL_COMMAND="$(CURL)" "$(ROOT_DIR)/build/scripts/wait-http" 'http://127.0.0.1:$(PROCTOR_OTEL_HEALTH_PORT)'

run: run-server ## Run the production-shaped single-node development lifecycle.

run-server: dev-tools webapp-build dev-up ## Build the webapp, start dependencies, and run the server in the foreground.
	@$(DEV_SERVER_ENV) $(GO) run $(GOFLAGS) -tags dev -trimpath -ldflags '$(SERVER_LDFLAGS)' ./server/cmd/proctor server

debug-ready: tools dev-tools webapp-build-debug dev-up ## Prepare the local stack and pinned debugger without starting a debug session.
	@mkdir -p "$(DEV_DIAGNOSTICS_DIR)"

debug-server: debug-ready ## Debug the local server interactively with Delve.
	@$(DEV_SERVER_ENV) "$(DLV)" debug --build-flags='-tags=dev' ./server/cmd/proctor --output "$(DEV_DIAGNOSTICS_DIR)/server-interactive" -- server

debug-server-dap: debug-ready ## Start a loopback-only Delve DAP server for VS Code or Neovim.
	@printf 'Delve DAP listening on 127.0.0.1:%s\n' '$(PROCTOR_DAP_PORT)'
	@$(DEV_SERVER_ENV) "$(DLV)" dap --listen="127.0.0.1:$(PROCTOR_DAP_PORT)"

debug-server-headless: debug-ready ## Start a loopback-only legacy Delve server for GoLand remote attach.
	@printf 'Delve headless server listening on 127.0.0.1:%s\n' '$(PROCTOR_DLV_PORT)'
	@$(DEV_SERVER_ENV) "$(DLV)" debug --headless --listen="127.0.0.1:$(PROCTOR_DLV_PORT)" --api-version=2 --accept-multiclient --build-flags='-tags=dev' ./server/cmd/proctor --output "$(DEV_DIAGNOSTICS_DIR)/server-headless" -- server

debug-test: tools ## Debug one package's tests (override DEBUG_MODULE, DEBUG_PACKAGE, and DEBUG_TEST).
	@DLV_COMMAND="$(DLV)" $(TEST_DIAGNOSTICS) debug $(TEST_DIAGNOSTIC_CONTEXT)

profile-test: ## Capture a test profile (DEBUG_PROFILE=cpu, memory, mutex, or block).
	@GO_COMMAND="$(GO)" $(TEST_DIAGNOSTICS) profile $(TEST_DIAGNOSTIC_CONTEXT) "$(DEBUG_PROFILE)"

profile-open: tools ## Inspect the selected test profile with the pinned pprof viewer.
	@"$(PPROF)" "$(DEV_DIAGNOSTICS_DIR)/$(DEBUG_PROFILE).pprof"

trace-test: ## Capture a Go execution trace for one package's tests.
	@GO_COMMAND="$(GO)" $(TEST_DIAGNOSTICS) trace $(TEST_DIAGNOSTIC_CONTEXT)

trace-open: tools ## Inspect the most recently captured test trace with the pinned viewer.
	@"$(TRACE)" "$(DEV_DIAGNOSTICS_DIR)/trace.out"

run-webapp: webapp-install ## Run Vite with HMR and proxy API/WebSocket traffic to Proctor.
	cd "$(WEBAPP_DIR)" && PROCTOR_SERVER_DEV_URL='http://127.0.0.1:$(PROCTOR_SERVER_PORT)' $(NPM) run dev

dev-down: ## Stop developer services without deleting persistent data.
	@$(DEV_COMPOSE) down --remove-orphans

dev-reset: ## Delete all developer containers and persistent volumes.
	@$(DEV_COMPOSE) down --volumes --remove-orphans
	@rm -f "$(DEV_SEED_CREDENTIALS_FILE)" "$(DEV_SEED_FIXTURE_FILE)" "$(DEV_SEED_IN_PROGRESS_FILE)"
	@rm -f "$(DEV_SEED_DIR)/journal.json" "$(DEV_SEED_DIR)/lock"
	@rm -f "$(DEV_SEED_DIR)"/.seed-*
	@rmdir "$(DEV_SEED_DIR)" 2>/dev/null || true

dev-logs: ## Follow dependency and observability logs.
	@$(DEV_COMPOSE) logs --follow

cluster-up: dev-tools dev-state container ## Start and health-wait for the three-node development cluster.
	@$(CLUSTER_DEV_COMPOSE) up --detach --wait postgres redis minio mailpit
	@$(CLUSTER_DEV_COMPOSE) run --rm minio-init
	+@$(MAKE) dev-apply-cluster
	@$(CLUSTER_DEV_COMPOSE) up --detach --no-deps --force-recreate --wait node-a node-b node-c
	@PROCTOR_PROMETHEUS_TARGETS_FILE=cluster-targets.json $(CLUSTER_DEV_COMPOSE) up --detach --no-deps --force-recreate --wait prometheus grafana loki jaeger otel-collector
	@$(CLUSTER_DEV_COMPOSE) up --detach --no-deps --force-recreate --wait gateway
	@CURL_COMMAND="$(CURL)" "$(ROOT_DIR)/build/scripts/wait-http" 'http://127.0.0.1:$(PROCTOR_OTEL_HEALTH_PORT)'

run-cluster: cluster-up ## Run the complete HA development topology and follow its logs.
	@$(CLUSTER_DEV_COMPOSE) logs --follow gateway node-a node-b node-c

run-haserver: run-cluster ## Mattermost-compatible alias for the HA development lifecycle.

cluster-down: ## Stop the clustered development topology without deleting data.
	@$(CLUSTER_DEV_COMPOSE) down --remove-orphans

cluster-logs: ## Follow gateway and all Proctor node logs.
	@$(CLUSTER_DEV_COMPOSE) logs --follow gateway node-a node-b node-c

cluster-diagnostics: ## Print bounded cluster state and logs for CI/failure diagnosis.
	@$(CLUSTER_DEV_COMPOSE) ps
	@$(CLUSTER_DEV_COMPOSE) logs --no-color --tail=300 gateway node-a node-b node-c prometheus otel-collector jaeger

cluster-smoke: cluster-up ## Certify readiness, metrics, load balancing, and one-node failure recovery.
	@CURL_COMMAND="$(CURL)" JQ_COMMAND="$(JQ)" PROCTOR_EXPECTED_VERSION='$(VERSION)' PROCTOR_EXPECTED_COMMIT='$(COMMIT)' "$(ROOT_DIR)/build/scripts/cluster-smoke" 'http://127.0.0.1:$(PROCTOR_CLUSTER_HTTP_PORT)' 'http://127.0.0.1:$(PROCTOR_PROMETHEUS_PORT)'
	@$(CLUSTER_DEV_COMPOSE) stop node-b
	@CURL_COMMAND="$(CURL)" JQ_COMMAND="$(JQ)" "$(ROOT_DIR)/build/scripts/cluster-smoke" 'http://127.0.0.1:$(PROCTOR_CLUSTER_HTTP_PORT)' 'http://127.0.0.1:$(PROCTOR_PROMETHEUS_PORT)' gateway-only
	@$(CLUSTER_DEV_COMPOSE) up --detach --no-deps --wait node-b
	@CURL_COMMAND="$(CURL)" JQ_COMMAND="$(JQ)" PROCTOR_EXPECTED_VERSION='$(VERSION)' PROCTOR_EXPECTED_COMMIT='$(COMMIT)' "$(ROOT_DIR)/build/scripts/cluster-smoke" 'http://127.0.0.1:$(PROCTOR_CLUSTER_HTTP_PORT)' 'http://127.0.0.1:$(PROCTOR_PROMETHEUS_PORT)'

metrics-urls: ## Print local observability endpoints.
	@printf 'Prometheus: http://127.0.0.1:%s\nGrafana:    http://127.0.0.1:%s\nLoki:       http://127.0.0.1:%s\nJaeger:     http://127.0.0.1:%s\n' '$(PROCTOR_PROMETHEUS_PORT)' '$(PROCTOR_GRAFANA_PORT)' '$(PROCTOR_LOKI_PORT)' '$(PROCTOR_JAEGER_UI_PORT)'
