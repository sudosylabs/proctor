# Copyright (c) 2026 Sudosy Labs. All rights reserved.
# SPDX-License-Identifier: AGPL-3.0-only

# Tracked product-build defaults. Operational values accept command-line,
# config.override.mk, and environment overrides. Repository Go/tool authority
# ignores ambient and file-based overrides; change it only on the Make command
# line so a contributor's shell cannot silently alter shared checks.

WEBAPP_DIR ?= $(ROOT_DIR)/webapp
DOCS_SITE_DIR ?= $(ROOT_DIR)/docs/site
SERVER_DIR ?= $(ROOT_DIR)/server
BUILD_DIR ?= $(ROOT_DIR)/.build
DEV_DIR ?= $(BUILD_DIR)/dev
DIST_DIR ?= $(ROOT_DIR)/dist
PACKAGE_DIR ?= $(DIST_DIR)/proctor

GO ?= go
NPM ?= npm
DOCKER ?= docker
COMPOSE ?= $(DOCKER) compose
CURL ?= curl
JQ ?= jq

ifneq ($(origin GO_VERSION),command line)
override GO_VERSION := $(shell awk '$$1 == "go" { print $$2; exit }' "$(ROOT_DIR)/go.work")
endif
ifneq ($(origin GOTOOLCHAIN),command line)
override GOTOOLCHAIN := go$(GO_VERSION)
endif
export GOTOOLCHAIN
ifneq ($(origin GOWORK),command line)
override GOWORK := $(ROOT_DIR)/go.work
endif
export GOWORK
ifneq ($(origin GO_HOST_OS),command line)
override GO_HOST_OS := $(shell $(GO) env GOHOSTOS)
endif
ifneq ($(origin GO_HOST_ARCH),command line)
override GO_HOST_ARCH := $(shell $(GO) env GOHOSTARCH)
endif

ifneq ($(origin TOOL_MODULE_DIR),command line)
override TOOL_MODULE_DIR := $(ROOT_DIR)/build/tools
endif
ifneq ($(origin TOOL_BIN_DIR),command line)
override TOOL_BIN_DIR := $(ROOT_DIR)/.build/bin
endif
ifneq ($(origin GOLANGCI_LINT),command line)
override GOLANGCI_LINT := $(TOOL_BIN_DIR)/golangci-lint
endif
ifneq ($(origin GOIMPORTS),command line)
override GOIMPORTS := $(TOOL_BIN_DIR)/goimports
endif
ifneq ($(origin GOPLS),command line)
override GOPLS := $(TOOL_BIN_DIR)/gopls
endif
ifneq ($(origin GOVULNCHECK),command line)
override GOVULNCHECK := $(TOOL_BIN_DIR)/govulncheck
endif
ifneq ($(origin DLV),command line)
override DLV := $(TOOL_BIN_DIR)/dlv
endif
ifneq ($(origin PPROF),command line)
override PPROF := $(TOOL_BIN_DIR)/pprof
endif
ifneq ($(origin TRACE),command line)
override TRACE := $(TOOL_BIN_DIR)/trace
endif

VERSION ?= dev
COMMIT ?= $(shell git -C "$(ROOT_DIR)" rev-parse HEAD 2>/dev/null || printf unknown)
# Capture the revision once. All targets in this invocation (including
# verification) must use the same identity even if another checkout commits.
COMMIT := $(COMMIT)
BUILD_TIME ?= $(shell git -C "$(ROOT_DIR)" show -s --format=%cI "$(COMMIT)" 2>/dev/null || printf unknown)
SOURCE_DATE_EPOCH ?= $(shell git -C "$(ROOT_DIR)" show -s --format=%ct "$(COMMIT)" 2>/dev/null || printf 0)

ifneq ($(origin GOFLAGS),command line)
override GOFLAGS := -buildvcs=false -mod=readonly
endif
export GOFLAGS
SERVER_LDFLAGS := -s -w -X github.com/sudosylabs/proctor/server/app.Version=$(VERSION) -X github.com/sudosylabs/proctor/server/app.Commit=$(COMMIT) -X github.com/sudosylabs/proctor/server/app.BuildTime=$(BUILD_TIME)

PROCTOR_COMPOSE_PROJECT_NAME ?= proctor-dev
PROCTOR_POSTGRES_PORT ?= 15432
PROCTOR_REDIS_PORT ?= 16379
PROCTOR_MINIO_PORT ?= 19000
PROCTOR_MINIO_CONSOLE_PORT ?= 19001
PROCTOR_MAILPIT_SMTP_PORT ?= 11025
PROCTOR_MAILPIT_HTTP_PORT ?= 18025
PROCTOR_PROMETHEUS_PORT ?= 19090
PROCTOR_GRAFANA_PORT ?= 13000
PROCTOR_LOKI_PORT ?= 13100
PROCTOR_OTEL_HEALTH_PORT ?= 13133
PROCTOR_OTEL_OTLP_HTTP_PORT ?= 14318
PROCTOR_JAEGER_UI_PORT ?= 16686
PROCTOR_SERVER_PORT ?= 8065
PROCTOR_SERVER_PUBLIC_URL ?= http://localhost:$(PROCTOR_SERVER_PORT)
PROCTOR_METRICS_PORT ?= 8067
PROCTOR_CLUSTER_HTTP_PORT ?= 18065
PROCTOR_DAP_PORT ?= 2345
PROCTOR_DLV_PORT ?= 2346
PROCTOR_E2E_COMPOSE_PROJECT_NAME ?= proctor-e2e
PROCTOR_E2E_SERVER_PORT ?= 28065
PROCTOR_E2E_POSTGRES_PORT ?= 25432
PROCTOR_E2E_MAILPIT_SMTP_PORT ?= 21025
PROCTOR_E2E_MAILPIT_HTTP_PORT ?= 28025
# Extra arguments for the end-to-end Playwright run, such as --grep or --debug.
E2E_ARGS ?=

PROCTOR_UID ?= $(shell id -u 2>/dev/null || printf 1000)
PROCTOR_GID ?= $(shell id -g 2>/dev/null || printf 1000)

# Read the Compose defaults so Dependabot updates both Compose and Make users.
compose-image = $(shell sed -n 's|^.*image: .*{$(1):-\([^}]*\)}[[:space:]]*$$|\1|p' "$(ROOT_DIR)/build/compose/compose-$(2).yaml" | head -n 1)
PROCTOR_POSTGRES_IMAGE ?= $(call compose-image,PROCTOR_POSTGRES_IMAGE,dependencies)
PROCTOR_REDIS_IMAGE ?= $(call compose-image,PROCTOR_REDIS_IMAGE,dependencies)
PROCTOR_MINIO_IMAGE ?= $(call compose-image,PROCTOR_MINIO_IMAGE,dependencies)
PROCTOR_MAILPIT_IMAGE ?= $(call compose-image,PROCTOR_MAILPIT_IMAGE,dependencies)
PROCTOR_PROMETHEUS_IMAGE ?= $(call compose-image,PROCTOR_PROMETHEUS_IMAGE,observability)
PROCTOR_GRAFANA_IMAGE ?= $(call compose-image,PROCTOR_GRAFANA_IMAGE,observability)
PROCTOR_LOKI_IMAGE ?= $(call compose-image,PROCTOR_LOKI_IMAGE,observability)
PROCTOR_OTEL_IMAGE ?= $(call compose-image,PROCTOR_OTEL_IMAGE,observability)
PROCTOR_JAEGER_IMAGE ?= $(call compose-image,PROCTOR_JAEGER_IMAGE,observability)
PROCTOR_HAPROXY_IMAGE ?= $(call compose-image,PROCTOR_HAPROXY_IMAGE,cluster)

PROCTOR_GO_IMAGE ?= golang:$(GO_VERSION)-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff
NODE_VERSION := $(strip $(shell cat "$(ROOT_DIR)/webapp/.nvmrc"))
PROCTOR_NODE_IMAGE ?= node:$(NODE_VERSION)-bookworm-slim@sha256:367679cf9792759492a486e4aa4b421764d71a9546a6dae8aab81a99eb797b3e
PROCTOR_BUILDENV_IMAGE ?= proctor-buildenv:go$(GO_VERSION)-node$(NODE_VERSION)
PROCTOR_RUNTIME_IMAGE ?= proctor:dev
PROCTOR_TRIVY_IMAGE ?= $(shell awk '$$1 == "FROM" { print $$2; exit }' "$(ROOT_DIR)/build/scanner/Dockerfile")
PROCTOR_BUILDENV_RUN_FLAGS ?=

DEV_CONFIG_DIR := $(DEV_DIR)/config
DEV_SECRETS_DIR := $(DEV_DIR)/secrets
DEV_LOG_DIR := $(DEV_DIR)/logs
DEV_DIAGNOSTICS_DIR := $(DEV_DIR)/diagnostics
DEV_ENV_FILE := $(DEV_SECRETS_DIR)/settings-environment
DEV_SERVER_ENV_FILE := $(DEV_CONFIG_DIR)/server-environment
DEV_METRICS_TOKEN_FILE := $(DEV_SECRETS_DIR)/metrics-token
DEV_METRICS_CERT_FILE := $(DEV_SECRETS_DIR)/metrics-certificate.pem
DEV_METRICS_KEY_FILE := $(DEV_SECRETS_DIR)/metrics-private-key.pem
DEV_SEED_DIR := $(DEV_DIR)/seed
DEV_SEED_PROFILE ?= desktop
DEV_SEED ?= 42
DEV_SEED_REFRESH ?= false
DEV_SEED_CREDENTIALS_FILE := $(DEV_SEED_DIR)/credentials.json
DEV_SEED_FIXTURE_FILE := $(DEV_SEED_DIR)/fixture.json
DEV_SEED_IN_PROGRESS_FILE := $(DEV_SEED_DIR)/in-progress.json
E2E_DIR := $(BUILD_DIR)/e2e

DEBUG_MODULE ?= server
DEBUG_PACKAGE ?= ./app
DEBUG_TEST ?= .
DEBUG_PROFILE ?= cpu
TEST_DIAGNOSTICS := "$(ROOT_DIR)/build/scripts/test-diagnostics"
TEST_DIAGNOSTIC_CONTEXT = "$(ROOT_DIR)" "$(DEBUG_MODULE)" "$(DEBUG_PACKAGE)" "$(DEBUG_TEST)" "$(DEV_DIAGNOSTICS_DIR)"

DEPENDENCIES_COMPOSE := $(ROOT_DIR)/build/compose/compose-dependencies.yaml
OBSERVABILITY_COMPOSE := $(ROOT_DIR)/build/compose/compose-observability.yaml
CLUSTER_COMPOSE := $(ROOT_DIR)/build/compose/compose-cluster.yaml

DEV_COMPOSE = PROCTOR_COMPOSE_PROJECT_NAME='$(PROCTOR_COMPOSE_PROJECT_NAME)' \
	PROCTOR_POSTGRES_PORT='$(PROCTOR_POSTGRES_PORT)' \
	PROCTOR_REDIS_PORT='$(PROCTOR_REDIS_PORT)' \
	PROCTOR_MINIO_PORT='$(PROCTOR_MINIO_PORT)' \
	PROCTOR_MINIO_CONSOLE_PORT='$(PROCTOR_MINIO_CONSOLE_PORT)' \
	PROCTOR_MAILPIT_SMTP_PORT='$(PROCTOR_MAILPIT_SMTP_PORT)' \
	PROCTOR_MAILPIT_HTTP_PORT='$(PROCTOR_MAILPIT_HTTP_PORT)' \
	PROCTOR_PROMETHEUS_PORT='$(PROCTOR_PROMETHEUS_PORT)' \
	PROCTOR_GRAFANA_PORT='$(PROCTOR_GRAFANA_PORT)' \
	PROCTOR_LOKI_PORT='$(PROCTOR_LOKI_PORT)' \
	PROCTOR_OTEL_HEALTH_PORT='$(PROCTOR_OTEL_HEALTH_PORT)' \
	PROCTOR_OTEL_OTLP_HTTP_PORT='$(PROCTOR_OTEL_OTLP_HTTP_PORT)' \
	PROCTOR_JAEGER_UI_PORT='$(PROCTOR_JAEGER_UI_PORT)' \
	PROCTOR_SERVER_PUBLIC_URL='$(PROCTOR_SERVER_PUBLIC_URL)' \
	PROCTOR_CLUSTER_HTTP_PORT='$(PROCTOR_CLUSTER_HTTP_PORT)' \
	PROCTOR_UID='$(PROCTOR_UID)' PROCTOR_GID='$(PROCTOR_GID)' \
	PROCTOR_POSTGRES_IMAGE='$(PROCTOR_POSTGRES_IMAGE)' \
	PROCTOR_REDIS_IMAGE='$(PROCTOR_REDIS_IMAGE)' \
	PROCTOR_MINIO_IMAGE='$(PROCTOR_MINIO_IMAGE)' \
	PROCTOR_MAILPIT_IMAGE='$(PROCTOR_MAILPIT_IMAGE)' \
	PROCTOR_PROMETHEUS_IMAGE='$(PROCTOR_PROMETHEUS_IMAGE)' \
	PROCTOR_GRAFANA_IMAGE='$(PROCTOR_GRAFANA_IMAGE)' \
	PROCTOR_LOKI_IMAGE='$(PROCTOR_LOKI_IMAGE)' \
	PROCTOR_OTEL_IMAGE='$(PROCTOR_OTEL_IMAGE)' \
	PROCTOR_JAEGER_IMAGE='$(PROCTOR_JAEGER_IMAGE)' \
	PROCTOR_HAPROXY_IMAGE='$(PROCTOR_HAPROXY_IMAGE)' \
	PROCTOR_RUNTIME_IMAGE='$(PROCTOR_RUNTIME_IMAGE)' \
	$(COMPOSE) -f '$(DEPENDENCIES_COMPOSE)' -f '$(OBSERVABILITY_COMPOSE)'

CLUSTER_DEV_COMPOSE = $(DEV_COMPOSE) -f '$(CLUSTER_COMPOSE)'

DEV_SERVER_ENV = "$(ROOT_DIR)/build/scripts/with-dev-server-env" "$(DEV_SERVER_ENV_FILE)"
