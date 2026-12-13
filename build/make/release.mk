# ---------------------------------------------------------------------------------------------
# Copyright (c) 2026 Sudosy Labs. All rights reserved.
# Licensed under the GNU Affero General Public License, version 3 only.
# See server/LICENSE in the project root for license information.
# SPDX-License-Identifier: AGPL-3.0-only
# ---------------------------------------------------------------------------------------------

.PHONY: package package-verify package-notices-update package-linux-amd64 package-linux-arm64 dist clean-dist

package: webapp-build ## Assemble the current-platform Proctor release directory.
	$(MAKE) -C "$(SERVER_DIR)" package \
		PACKAGE_DIR="$(abspath $(PACKAGE_DIR))" \
		WEBAPP_DIST_DIR="$(abspath $(WEBAPP_DIR)/dist)" \
		GO_BUILD_FLAGS='$(GOFLAGS) -trimpath' \
		GO_LDFLAGS='$(SERVER_LDFLAGS)'
	@"$(ROOT_DIR)/build/scripts/package-support" "$(ROOT_DIR)" "$(PACKAGE_DIR)" "$(VERSION)" "$(COMMIT)" "$(BUILD_TIME)" "$(SOURCE_DATE_EPOCH)"
	$(call desktop-admission,$(abspath $(PACKAGE_DIR)))

package-verify: package ## Verify packaged identity, configuration, hosted assets, and dependency notices.
	@test -x "$(PACKAGE_DIR)/proctor"
	@test -x "$(PACKAGE_DIR)/proctor-healthcheck"
	@test -f "$(PACKAGE_DIR)/webapp/dist/webapp-build.json"
	@test -f "$(PACKAGE_DIR)/deploy/systemd/proctor.service"
	@for example in compose.yaml .env.example proctor.env.example; do \
		cmp "$(ROOT_DIR)/deploy/compose/$$example" "$(PACKAGE_DIR)/deploy/compose/$$example" || exit 1; \
	done
	@test ! -e "$(PACKAGE_DIR)/deploy/compose/.env" && test ! -e "$(PACKAGE_DIR)/deploy/compose/proctor.env"
	@cmp "$(ROOT_DIR)/deploy/proctor-release.pub" "$(PACKAGE_DIR)/deploy/proctor-release.pub"
	@test -f "$(PACKAGE_DIR)/LICENSES/Apache-2.0.txt"
	@test -f "$(PACKAGE_DIR)/LICENSES/BSD-3-Clause.txt"
	@test -f "$(PACKAGE_DIR)/BUILD_METADATA"
	@test -s "$(PACKAGE_DIR)/desktop-admission.json"
	@node "$(ROOT_DIR)/build/ci/package-notices.mjs" --go="$(GO)" "$(PACKAGE_DIR)"
	@"$(PACKAGE_DIR)/proctor" version | grep -F '$(COMMIT)' >/dev/null

# The host and both Linux packages ship different modules (procfs is Linux
# only), so the inventory covers all three.
package-notices-update: package ## Rewrite server/LICENSES for the dependencies the release packages ship.
	$(call package-linux,amd64,$(DIST_DIR)/proctor-linux-amd64)
	$(call package-linux,arm64,$(DIST_DIR)/proctor-linux-arm64)
	@node "$(ROOT_DIR)/build/ci/package-notices.mjs" --update --go="$(GO)" \
		"$(PACKAGE_DIR)" "$(DIST_DIR)/proctor-linux-amd64" "$(DIST_DIR)/proctor-linux-arm64"

# One Linux package recipe feeds the release archives and the runtime image:
# $(1) is the Go architecture and $(2) the fresh package directory.
define package-linux
	GOOS=linux GOARCH=$(1) CGO_ENABLED=0 $(MAKE) -C "$(SERVER_DIR)" package \
		PACKAGE_DIR="$(2)" \
		WEBAPP_DIST_DIR="$(abspath $(WEBAPP_DIR)/dist)" \
		GO_BUILD_FLAGS='$(GOFLAGS) -trimpath' \
		GO_LDFLAGS='$(SERVER_LDFLAGS)'
	@"$(ROOT_DIR)/build/scripts/package-support" "$(ROOT_DIR)" "$(2)" "$(VERSION)" "$(COMMIT)" "$(BUILD_TIME)" "$(SOURCE_DATE_EPOCH)"
	$(call desktop-admission,$(2))
endef

define desktop-admission
	cd "$(SERVER_DIR)" && GOOS=$(GO_HOST_OS) GOARCH=$(GO_HOST_ARCH) $(GO) run $(GOFLAGS) ./cmd/ptool release desktop-admission > "$(1)/desktop-admission.json"
endef

package-linux-amd64: webapp-build ## Assemble the Linux amd64 release directory.
	$(call package-linux,amd64,$(DIST_DIR)/proctor-linux-amd64)
	@node "$(ROOT_DIR)/build/ci/package-notices.mjs" --go="$(GO)" "$(DIST_DIR)/proctor-linux-amd64"

package-linux-arm64: webapp-build ## Assemble the Linux arm64 release directory.
	$(call package-linux,arm64,$(DIST_DIR)/proctor-linux-arm64)
	@node "$(ROOT_DIR)/build/ci/package-notices.mjs" --go="$(GO)" "$(DIST_DIR)/proctor-linux-arm64"

dist: package-linux-amd64 package-linux-arm64 ## Create deterministic Linux archives and SHA-256 checksums.
	cd "$(SERVER_DIR)" && $(GO) run $(GOFLAGS) ./cmd/ptool release archive \
		--source "$(DIST_DIR)/proctor-linux-amd64" \
		--output "$(DIST_DIR)/proctor-$(VERSION)-linux-amd64.tar.gz" \
		--prefix proctor --epoch '$(SOURCE_DATE_EPOCH)'
	cd "$(SERVER_DIR)" && $(GO) run $(GOFLAGS) ./cmd/ptool release archive \
		--source "$(DIST_DIR)/proctor-linux-arm64" \
		--output "$(DIST_DIR)/proctor-$(VERSION)-linux-arm64.tar.gz" \
		--prefix proctor --epoch '$(SOURCE_DATE_EPOCH)'
	node "$(ROOT_DIR)/build/ci/release.mjs" checksums "$(DIST_DIR)" \
		proctor-$(VERSION)-linux-amd64.tar.gz proctor-$(VERSION)-linux-arm64.tar.gz

clean-dist: ## Remove release output only.
	@test "$(DIST_DIR)" = "$(ROOT_DIR)/dist"
	rm -rf "$(DIST_DIR)"

.PHONY: package-rehearse
package-rehearse: package-verify ## Exercise a native release and restore a private synthetic installation.
	$(GO) build $(GOFLAGS) -o "$(abspath $(PACKAGE_DIR)).ptool" ./server/cmd/ptool
	@"$(ROOT_DIR)/build/scripts/rehearse-release" local "$(abspath $(PACKAGE_DIR))" "$(abspath $(PACKAGE_DIR)).ptool" "$(SERVER_DIR)/compose.yaml"

.PHONY: release-rehearse
release-rehearse: ## Rehearse a signed Linux archive and restore at its source revision.
	@test -f "$(RELEASE_ARCHIVE)" || { echo "Set RELEASE_ARCHIVE to the native Linux release archive" >&2; exit 2; }
	@mkdir -p "$(BUILD_DIR)/bin"
	$(GO) build $(GOFLAGS) -o "$(BUILD_DIR)/bin/rehearsal-ptool" ./server/cmd/ptool
	@"$(ROOT_DIR)/build/scripts/rehearse-release" signed "$(abspath $(RELEASE_ARCHIVE))" "$(BUILD_DIR)/bin/rehearsal-ptool" "$(SERVER_DIR)/compose.yaml"
