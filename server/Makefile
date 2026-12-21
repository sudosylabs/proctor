# ---------------------------------------------------------------------------------------------
# Copyright (c) 2026 Sudosy Labs. All rights reserved.
# Licensed under the GNU Affero General Public License, version 3 only.
# See LICENSE in the server module root for license information.
# SPDX-License-Identifier: AGPL-3.0-only
# ---------------------------------------------------------------------------------------------

SHELL := /bin/sh
GO_TEST ?= go test
# Extra flags for race-enabled runs; CI caps package parallelism here because
# race-instrumented test binaries need several times the memory of plain ones.
GO_TEST_RACE_FLAGS ?=
COMPOSE := docker compose -f compose.yaml
PROCTOR_POSTGRES_PORT ?= 15432
PROCTOR_REDIS_PORT ?= 16379
# The Redis image compose.yaml starts, for suites that bring up their own.
PROCTOR_REDIS_IMAGE ?= $(shell sed -n 's|^.*image: .*{PROCTOR_REDIS_IMAGE:-\([^}]*\)}[[:space:]]*$$|\1|p' compose.yaml | head -n 1)
PROCTOR_MINIO_PORT ?= 19000
PROCTOR_MAILPIT_SMTP_PORT ?= 11025
PROCTOR_MAILPIT_HTTP_PORT ?= 18025
PROCTOR_TEST_DATABASE_URL ?= postgres://proctor:proctor@127.0.0.1:$(PROCTOR_POSTGRES_PORT)/proctor?sslmode=disable
PROCTOR_TEST_REDIS_ADDRESS ?= 127.0.0.1:$(PROCTOR_REDIS_PORT)
PROCTOR_TEST_S3_ENDPOINT ?= 127.0.0.1:$(PROCTOR_MINIO_PORT)
PROCTOR_TEST_MAIL_SMTP_ADDRESS ?= 127.0.0.1:$(PROCTOR_MAILPIT_SMTP_PORT)
PROCTOR_TEST_MAILPIT_HTTP_URL ?= http://127.0.0.1:$(PROCTOR_MAILPIT_HTTP_PORT)
GOPRIVATE ?= github.com/sudosylabs/proctor

export PROCTOR_POSTGRES_PORT PROCTOR_REDIS_PORT PROCTOR_MINIO_PORT PROCTOR_MAILPIT_SMTP_PORT PROCTOR_MAILPIT_HTTP_PORT GOPRIVATE

.PHONY: check architecture generate errors-generate errors-check actions-check i18n-check openapi-build openapi-check openapi-validate openapi-agreement asyncapi-build asyncapi-check test test-race vet build package mail-templates-install mail-templates-generate mail-templates-check mail-templates-test mail-preview postgres-up postgres-down postgres-logs redis-up redis-logs minio-up minio-logs mailpit-up mailpit-down mailpit-logs integration-all integration-postgres integration-rehearse integration-redis integration-s3 integration-providers integration-realtime independent-modules phase-file-jobs phase-access-onboarding phase-transactional-mail conformance-postgres conformance-realtime integration-package independent-packages independent-server-build independent-server-test

check: architecture errors-check actions-check i18n-check openapi-agreement asyncapi-check test test-race vet

architecture:
	$(GO_TEST) ./architecture

# generate reruns every code generator in the module: the HTTP error mapping,
# the OpenAPI and AsyncAPI artifacts, the typed model IDs, and the timer and
# retry Store layers. It must leave a clean tree unchanged. Mail template HTML
# needs Node and stays in mail-templates-generate.
generate: errors-generate openapi-build asyncapi-build
	go generate ./...

errors-generate:
	go run ./cmd/ptool errors generate

errors-check:
	go run ./cmd/ptool errors check

actions-check:
	go run ./cmd/ptool actions check

i18n-check:
	go run ./cmd/ptool i18n check

openapi-build:
	go run ./cmd/ptool openapi build

openapi-check:
	go run ./cmd/ptool openapi check

openapi-validate: openapi-check
	$(GO_TEST) ./internal/openapidoc
	$(GO_TEST) ./httpapi -run 'OpenAPISchemaIsValid$$'

asyncapi-build:
	go run ./cmd/ptool asyncapi build

asyncapi-check:
	go run ./cmd/ptool asyncapi check

openapi-agreement: openapi-validate
	$(GO_TEST) ./httpapi -run 'OpenAPI'

test:
	$(GO_TEST) ./...
	$(GO_TEST) -tags dev -run '^TestServiceEnvironment' .

# CI runs the slowest packages on machines of their own: each run names its
# packages in TEST_RACE_PACKAGES. The last run leaves all of those out with
# TEST_RACE_EXCLUDE, so a new package always lands in one of them.
TEST_RACE_PACKAGES ?= ./...
TEST_RACE_EXCLUDE ?=

test-race:
	@set -eu; \
	packages=$$(go list $(TEST_RACE_PACKAGES)); \
	$(if $(strip $(TEST_RACE_EXCLUDE)),excluded=$$(go list $(TEST_RACE_EXCLUDE)); packages=$$(printf '%s\n' "$$packages" | grep -vxF "$$excluded");) \
	$(GO_TEST) -race $(GO_TEST_RACE_FLAGS) $$packages

vet:
	go vet ./...

build:
	go build ./...

PACKAGE_DIR ?= dist/proctor
WEBAPP_DIST_DIR ?= ../webapp/dist
GO_LDFLAGS ?=
GO_BUILD_FLAGS ?=

package:
	@test ! -e "$(PACKAGE_DIR)" || (echo 'package output already exists; choose a new PACKAGE_DIR or remove it explicitly' >&2; exit 2)
	@test -f "$(WEBAPP_DIST_DIR)/index.html" || (echo 'webapp distribution is missing index.html; run the root package target' >&2; exit 2)
	@test -f "$(WEBAPP_DIST_DIR)/webapp-build.json" || (echo 'webapp distribution is missing webapp-build.json; run the root package target' >&2; exit 2)
	mkdir -p "$(PACKAGE_DIR)/webapp/dist"
	go build $(GO_BUILD_FLAGS) -ldflags '$(GO_LDFLAGS)' -o "$(PACKAGE_DIR)/proctor" ./cmd/proctor
	go build $(GO_BUILD_FLAGS) -ldflags '$(GO_LDFLAGS)' -o "$(PACKAGE_DIR)/proctor-healthcheck" ./cmd/proctor-healthcheck
	cp -R "$(WEBAPP_DIST_DIR)/." "$(PACKAGE_DIR)/webapp/dist"
	cp LICENSE NOTICE "$(PACKAGE_DIR)/"
	cp -R LICENSES "$(PACKAGE_DIR)/LICENSES"

mail-templates-install:
	$(MAKE) -C templates install

mail-templates-generate:
	$(MAKE) -C templates generate

mail-templates-check:
	$(MAKE) -C templates check

mail-templates-test:
	$(MAKE) -C templates test

mail-preview:
	@test -n "$(OUTPUT)" || (echo 'usage: make -C server mail-preview OUTPUT=/path/to/previews' >&2; exit 2)
	go run ./cmd/mailpreview -output "$(OUTPUT)"

postgres-up:
	$(COMPOSE) up --detach --wait postgres

postgres-down:
	$(COMPOSE) down --remove-orphans

postgres-logs:
	$(COMPOSE) logs postgres

redis-up:
	$(COMPOSE) up --detach --wait redis

redis-logs:
	$(COMPOSE) logs redis

minio-up:
	$(COMPOSE) up --detach --wait minio

minio-logs:
	$(COMPOSE) logs minio

mailpit-up:
	$(COMPOSE) up --detach --wait mailpit

mailpit-down:
	$(COMPOSE) down --remove-orphans

mailpit-logs:
	$(COMPOSE) logs mailpit

# Each database-backed test package creates its own database (internal/testdb),
# so packages run in parallel. Two at a time keeps the 16 GB CI runner clear of
# memory pressure. The dev seed reads Mailpit, which the mail certification
# test clears, so it runs alone after the rest.
INTEGRATION_PACKAGE_PARALLELISM ?= 2
# Tests run in parallel within a package, each on its own database copy. Each
# holds up to 12 connections, so 2 packages of 4 stay well inside PostgreSQL's
# default of 100.
INTEGRATION_TEST_PARALLELISM ?= 4

# The packages with an integration-tagged file. The others hold no test that
# needs a service, and the test target already runs them.
INTEGRATION_PACKAGES = $(shell grep -rlE '^//go:build .*integration' --include='*.go' . | xargs -n1 dirname | sort -u)
# CI runs the longest packages as integration-package jobs and leaves them out
# here, so a new package always lands in this target.
INTEGRATION_EXCLUDE ?=

INTEGRATION_SERVICES_ENV = PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
	PROCTOR_TEST_S3_ENDPOINT='$(PROCTOR_TEST_S3_ENDPOINT)' \
	PROCTOR_TEST_REDIS_ADDRESS='$(PROCTOR_TEST_REDIS_ADDRESS)' \
	PROCTOR_TEST_MAIL_SMTP_ADDRESS='$(PROCTOR_TEST_MAIL_SMTP_ADDRESS)' \
	PROCTOR_TEST_MAILPIT_HTTP_URL='$(PROCTOR_TEST_MAILPIT_HTTP_URL)'

integration-all:
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres redis mailpit minio; \
	$(INTEGRATION_SERVICES_ENV) \
		$(GO_TEST) -tags=integration -timeout=25m -p=$(INTEGRATION_PACKAGE_PARALLELISM) -parallel=$(INTEGRATION_TEST_PARALLELISM) $(filter-out ./cmd/ptool/devseed $(INTEGRATION_EXCLUDE),$(INTEGRATION_PACKAGES)) -count=1; \
	$(INTEGRATION_SERVICES_ENV) \
		$(GO_TEST) -tags=integration -timeout=25m ./cmd/ptool/devseed -count=1

# integration-package runs one package alone, with the database load
# integration-all spreads over two. SHARD=1/2 runs the first half of its tests.
integration-package:
	@test -n "$(PACKAGE)" || { echo 'PACKAGE is required, such as ./store/sqlstore' >&2; exit 2; }
	@set -eu; \
	selection=$$(node ../build/ci/test-shard.mjs '$(or $(SHARD),1/1)' '$(PACKAGE)'); \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres redis mailpit minio; \
	$(INTEGRATION_SERVICES_ENV) \
		$(GO_TEST) -tags=integration -timeout=25m -parallel=8 "$$selection" $(PACKAGE) -count=1

# integration-postgres discovers every integration-tagged test in the
# PostgreSQL-backed packages, so a new test runs without editing this file.
# Only tests owned by a target with another service are skipped here; the S3
# variants in the module-root package skip themselves without VFS_S3_*.
INTEGRATION_POSTGRES_PACKAGES := . ./app ./integration ./cmd/proctor/commands ./settings/runtime ./store/sqlstore
INTEGRATION_POSTGRES_SKIP := ^(TestWebSocket(Integration|TwoNodeConformance)|TestTransactionalMailPhaseCertification)$$

integration-postgres:
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration -timeout=90m -p=$(INTEGRATION_PACKAGE_PARALLELISM) -parallel=$(INTEGRATION_TEST_PARALLELISM) $(INTEGRATION_POSTGRES_PACKAGES) -skip '$(INTEGRATION_POSTGRES_SKIP)' -count=1

# integration-rehearse runs the sqlstore suite with every transaction body run
# twice (PROCTOR_TEST_REHEARSE_RETRIES): a body that keeps state across
# attempts, or acts outside its transaction, fails it. It doubles the suite's
# time, so the nightly stress workflow runs it instead of every pull request.
integration-rehearse:
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' PROCTOR_TEST_REHEARSE_RETRIES=1 \
		$(GO_TEST) -tags=integration -timeout=60m -parallel=$(INTEGRATION_TEST_PARALLELISM) ./store/sqlstore -count=1

# integration-changed stresses the integration tests a change adds or edits,
# against the base revision BASE, with every service they may need.
integration-changed:
	@test -n "$(BASE)" || { echo 'BASE is required: the revision the change is compared with' >&2; exit 2; }
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres redis mailpit minio; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
	PROCTOR_TEST_S3_ENDPOINT='$(PROCTOR_TEST_S3_ENDPOINT)' \
	PROCTOR_TEST_REDIS_ADDRESS='$(PROCTOR_TEST_REDIS_ADDRESS)' \
	PROCTOR_TEST_MAIL_SMTP_ADDRESS='$(PROCTOR_TEST_MAIL_SMTP_ADDRESS)' \
	PROCTOR_TEST_MAILPIT_HTTP_URL='$(PROCTOR_TEST_MAILPIT_HTTP_URL)' \
		node ../build/ci/changed-tests.mjs '$(BASE)' --integration

# The cache module's compose file is for running its suite on its own; the
# server's run uses the server's Redis image so both always test the same one.
integration-redis:
	$(MAKE) -C ../packages/cache \
		CACHE_REDIS_IMAGE='$(PROCTOR_REDIS_IMAGE)' \
		CACHE_REDIS_PORT='$(PROCTOR_REDIS_PORT)' \
		CACHE_REDIS_ADDRESS='$(PROCTOR_TEST_REDIS_ADDRESS)' \
		conformance-redis

integration-s3:
	@set -eu; \
	cleanup() { docker compose -f '$(CURDIR)/compose.yaml' down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres minio; \
	cd ../packages/vfs; \
	VFS_S3_ENDPOINT='$(PROCTOR_TEST_S3_ENDPOINT)' \
	VFS_S3_BUCKET='proctor-test' \
	VFS_S3_ACCESS_KEY='proctorminio' \
	VFS_S3_SECRET_KEY='proctorminio-secret' \
	VFS_S3_SECURE='false' \
	VFS_S3_CREATE_BUCKET='true' \
		GOWORK=off $(GO_TEST) ./s3 -run '^TestIntegrationConformance$$' -count=1; \
	cd ../../server; \
	VFS_S3_ENDPOINT='$(PROCTOR_TEST_S3_ENDPOINT)' \
	VFS_S3_BUCKET='proctor-test' \
	VFS_S3_ACCESS_KEY='proctorminio' \
	VFS_S3_SECRET_KEY='proctorminio-secret' \
	VFS_S3_SECURE='false' \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration . -run '^(TestFilePurgeStorageIntegrationOnS3|TestAttemptWorkspaceContentIntegrationOnS3)$$' -count=1

independent-modules: independent-packages independent-server-build independent-server-test

independent-packages:
	@set -eu; \
	for module in ../packages/cache ../packages/mail ../packages/vfs; do \
		(cd "$$module" && \
			GOWORK=off $(GO_TEST) ./... && \
			GOWORK=off $(GO_TEST) -race $(GO_TEST_RACE_FLAGS) ./... && \
			GOWORK=off go vet ./... && \
			GOWORK=off go build ./...); \
	done

independent-server-build:
	GOWORK=off go vet ./...
	GOWORK=off go build ./...

independent-server-test:
	GOWORK=off $(GO_TEST) ./...
	GOWORK=off $(GO_TEST) -race $(GO_TEST_RACE_FLAGS) ./...

phase-file-jobs: check integration-postgres integration-s3 independent-modules

phase-access-onboarding: check
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./integration -run '^TestAccessAndOnboardingServerPhaseCertification$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./app -run '^TestJobRunnerRecoversNodeLossAroundADurableDomainCommit$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^TestAuthenticationTerminalCommitsRecheckCurrentAccessPolicy$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^TestBrowserAuthenticationMaintenanceIsBoundedAndMultiNodeSafe$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^TestDesktopAuthorizationExchangeSerializesWithConcurrentUserDisable$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^TestDesktopAuthorizationIssueCodeSerializesWithConcurrentUserDisableAcrossNodes$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^(TestExamSittingReconciliationAndInvitationAcceptanceShareUserClassLockOrder|TestDisabledSittingReconciliationAndInvitationAcceptanceUseUserSingletonClassOrder)$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./store/sqlstore -run '^TestMigrationsRoundTrip$$' -count=1

phase-transactional-mail: check integration-postgres independent-modules mail-templates-check mail-templates-test
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres mailpit; \
	cd ../packages/mail; \
	MAIL_SMTP_ADDRESS='$(PROCTOR_TEST_MAIL_SMTP_ADDRESS)' \
		GOWORK=off $(GO_TEST) ./smtp -run '^TestIntegrationConformance$$' -count=1; \
	cd ../../server; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
	PROCTOR_TEST_MAIL_SMTP_ADDRESS='$(PROCTOR_TEST_MAIL_SMTP_ADDRESS)' \
	PROCTOR_TEST_MAILPIT_HTTP_URL='$(PROCTOR_TEST_MAILPIT_HTTP_URL)' \
		$(GO_TEST) -tags=integration ./integration -run '^TestTransactionalMailPhaseCertification$$' -count=1

integration-providers:
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
		$(GO_TEST) -tags=integration ./integration -run '^Test(CAS|OIDC)ExternalAuthenticationIntegration$$' -count=1

integration-realtime:
	@set -eu; \
	cleanup() { $(COMPOSE) down --remove-orphans; }; \
	trap cleanup EXIT INT TERM; \
	$(COMPOSE) up --detach --wait postgres redis; \
	$(GO_TEST) -tags=integration ./cluster/memberlist -run '^(TestAdmissionFailureWithdrawsBeforeRetryAndJoinFailureRemainsNonfatal|TestLateIncompatiblePeerIsRejectedByContinuousAdmission|TestAbruptStableIDRestartReclaimsDeadAddress|TestMemberlistKeyringSupportsRollingPrimaryRotation|TestMemberlistPeriodicallyDiscoversAndJoinsPeersAfterStartup)$$' -count=1; \
	PROCTOR_TEST_DATABASE_URL='$(PROCTOR_TEST_DATABASE_URL)' \
	PROCTOR_TEST_REDIS_ADDRESS='$(PROCTOR_TEST_REDIS_ADDRESS)' \
		$(GO_TEST) -tags=integration ./integration -run '^TestWebSocket(Integration|TwoNodeConformance)$$' -count=1

conformance-postgres: integration-postgres

conformance-realtime: integration-realtime
