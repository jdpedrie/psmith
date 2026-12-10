# Repository command contract.
#
# Every target here is an outbound interface: pre-commit hooks, the plans in
# docs/plan/ and the documents invoke them by name. AGENTS.md documents what
# each one does; this file is the single implementation. Do not add a command
# to a document without adding it here first: `make docs-check` fails on a
# document that names a target this file does not define.

.DEFAULT_GOAL := help

.PHONY: help setup ios-e2e mac-e2e proto lint build run tidy migrate-up migrate-down sqlc test test-impacted coverage secrets-scan no-todo docs-check test-tools ci web-generate swift-build swift-test swift-test-l1 swift-test-l2 swift-test-l2-record mac-build mac-run mac-app mac-app-run ios-project ios-build ios-app-run logos-png logos-web app-icons

TOOLS_BIN := ./.bin/tools
PYTHON    ?= python3

# The ref `make test-impacted` diffs against. Empty lets the stack script pick
# the merge-base with master.
BASE ?=

# gitleaks is pinned so the pre-commit hook and `make secrets-scan` use the
# same rule engine, and installed here rather than taken from PATH so the hook
# cannot silently no-op when the tool is absent. The stamp carries the
# version, so moving the pin rebuilds the tool.
GITLEAKS_VERSION ?= v8.28.0
GITLEAKS         := $(TOOLS_BIN)/gitleaks
GITLEAKS_STAMP   := $(TOOLS_BIN)/.gitleaks-$(GITLEAKS_VERSION)

$(GITLEAKS_STAMP):
	bash scripts/install-gitleaks.sh $(GITLEAKS_VERSION) $(GITLEAKS)
	touch $@

help: ## List the documented targets.
	@grep -hE '^[a-z][a-z0-9_-]*:.*?## ' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

setup: $(GITLEAKS_STAMP) ## Verify tool versions; install pinned tools and the pre-commit hooks.
	bash scripts/check-tools.sh
	pre-commit install --install-hooks

TEMPL_VERSION ?= v0.3.1020

# Version identifier stamped into every artifact: the short commit
# hash, plus a +YYYYMMDDHHMM suffix when the working tree differs
# from HEAD — a dirty build must not masquerade as its base commit.
# Surfaces: psmithd (AuthService.Probe + web footer), the Mac app
# bundle plist, and the iOS app plist (stamped by an Xcode build
# phase, see clients/psmithd-ios/project.yml, which recomputes this
# same value so direct-from-Xcode builds stay honest).
PSMITH_VERSION := $(shell git rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M)$(shell git diff --quiet HEAD 2>/dev/null || echo +$(shell date +%Y%m%d%H%M))
GO_VERSION_FLAGS := -ldflags "-X github.com/jdpedrie/psmith/server/auth.buildVersion=$(PSMITH_VERSION)"

GOOSE_DRIVER ?= postgres
GOOSE_DBSTRING ?= postgres://clark:clark@localhost:5433/clark?sslmode=disable
GOOSE_MIGRATION_DIR ?= db/migrations

proto:
	buf generate

# The next five call scripts/stack/, which binds the command contract to this
# project's languages (docs/development/README.md, "The stack scripts").

lint: ## gofmt, buf lint and go vet, in check mode.
	bash scripts/stack/lint.sh

build: ## Build psmithd into ./bin and compile every Go package.
	PSMITH_VERSION="$(PSMITH_VERSION)" bash scripts/stack/build.sh

run:
	go run $(GO_VERSION_FLAGS) ./cmd/psmithd

tidy:
	go mod tidy

sqlc:
	sqlc generate

# Regenerate the web client's templ templates (server/web/*.templ -> *_templ.go).
# Run after editing any .templ file; the generated files are checked in.
web-generate:
	go run github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION) generate ./server/web/

migrate-up:
	GOOSE_DRIVER=$(GOOSE_DRIVER) GOOSE_DBSTRING="$(GOOSE_DBSTRING)" GOOSE_MIGRATION_DIR=$(GOOSE_MIGRATION_DIR) goose up

migrate-down:
	GOOSE_DRIVER=$(GOOSE_DRIVER) GOOSE_DBSTRING="$(GOOSE_DBSTRING)" GOOSE_MIGRATION_DIR=$(GOOSE_MIGRATION_DIR) goose down

test: ## The full Go suite. Needs the test Postgres on port 5433.
	bash scripts/stack/test.sh

test-impacted: ## Only the tests a change is likely to affect. BASE=<ref> sets what to diff against.
	bash scripts/stack/test-impacted.sh $(BASE)

coverage: ## 100% on every entry of docs/guardrails/coverage-critical.txt.
	bash scripts/check-coverage.sh

secrets-scan: $(GITLEAKS_STAMP) ## gitleaks over the full history.
	$(GITLEAKS) detect --no-banner --redact --config .gitleaks.toml

no-todo: ## No untracked work markers in code.
	bash scripts/no-todo.sh

docs-check: ## Links, the docs index, the plan's status, ADRs, skills, commands.
	$(PYTHON) tools/repocheck/repocheck.py

test-tools: ## The tests of the repository's own checkers.
	$(PYTHON) tools/repocheck/repocheck_test.py
	bash scripts/no-todo_test.sh
	bash scripts/check-coverage_test.sh

# Everything that must pass before a merge, in order. There is no hosted CI
# yet (docs/plan/open-decisions.md); this target is the contract one would run.
ci: lint secrets-scan no-todo test swift-test coverage test-tools docs-check ## Everything that gates a merge.

swift-build:
	cd clients/PsmithSwift && swift build

# Layer 1 (behavior) tests: PsmithKit integration tests against a freshly-
# spawned psmithd subprocess. Each test gets a uuid-suffixed user; the server
# binds an ephemeral port and uses an isolated, per-process database that's
# dropped at exit.
swift-test-l1:
	cd clients/PsmithSwift && swift test --filter PsmithKitTests --filter PsmithUITests

# Layer 2 (layout) tests: PsmithMac SwiftUI snapshot tests. References live
# in clients/psmithd-mac/Tests/PsmithMacSnapshotTests/__Snapshots__/ and are
# checked into git. Compares pixels against the committed baselines and
# fails on diff. NSHostingView's `cacheDisplay(in:to:)` doesn't capture
# Liquid Glass / Metal effects; baselines therefore record text + layout
# structure (which is where most regressions land anyway).
# --no-parallel: the event tests drive offscreen windows with real events,
# and suites doing that side by side interfere (the row-rename and
# compress-drag tests fail in a parallel run and pass alone).
swift-test-l2:
	cd clients/psmithd-mac && swift test --no-parallel --filter PsmithMacSnapshotTests

# Re-baseline after intentional UI changes — sets the pointfreeco
# RECORD_SNAPSHOTS env var so every assertion writes its current output
# to disk (overwriting committed PNGs). Review the diff in git before
# committing.
swift-test-l2-record:
	cd clients/psmithd-mac && RECORD_SNAPSHOTS=1 swift test --no-parallel --filter PsmithMacSnapshotTests

# Run all swift tests — L1 (behavior) + L2 (layout snapshots).
swift-test: swift-test-l1 swift-test-l2

mac-build:
	# --product (not --target) so SwiftPM runs the link step and
	# writes .build/debug/PsmithMac. `--target` alone compiles
	# without linking, leaving mac-app's cp step looking for a
	# binary that was never produced.
	cd clients/psmithd-mac && swift build --product PsmithMac

mac-run:
	cd clients/psmithd-mac && swift run PsmithMac

# Generates AppIcon.icns from the source PNG. Apple's iconutil expects a
# .iconset directory containing per-size pngs; sips downsamples the source.
clients/psmithd-mac/AppBundle/AppIcon.icns: clients/psmithd-mac/AppBundle/AppIcon.png
	rm -rf clients/psmithd-mac/AppBundle/AppIcon.iconset
	mkdir -p clients/psmithd-mac/AppBundle/AppIcon.iconset
	sips -z 16 16     clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_16x16.png      >/dev/null
	sips -z 32 32     clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_16x16@2x.png   >/dev/null
	sips -z 32 32     clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_32x32.png      >/dev/null
	sips -z 64 64     clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_32x32@2x.png   >/dev/null
	sips -z 128 128   clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_128x128.png    >/dev/null
	sips -z 256 256   clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_128x128@2x.png >/dev/null
	sips -z 256 256   clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_256x256.png    >/dev/null
	sips -z 512 512   clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_256x256@2x.png >/dev/null
	sips -z 512 512   clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_512x512.png    >/dev/null
	sips -z 1024 1024 clients/psmithd-mac/AppBundle/AppIcon.png --out clients/psmithd-mac/AppBundle/AppIcon.iconset/icon_512x512@2x.png >/dev/null
	iconutil -c icns clients/psmithd-mac/AppBundle/AppIcon.iconset -o clients/psmithd-mac/AppBundle/AppIcon.icns
	rm -rf clients/psmithd-mac/AppBundle/AppIcon.iconset

# Wraps the SwiftPM-built executable in a .app bundle so macOS sees it as a
# proper app (registers a CFBundleIdentifier, gets a Dock icon, can be
# screenshot/automated by tools that filter by bundle).
mac-app: mac-build clients/psmithd-mac/AppBundle/AppIcon.icns
	rm -rf clients/psmithd-mac/.build/PsmithMac.app
	mkdir -p clients/psmithd-mac/.build/PsmithMac.app/Contents/MacOS
	mkdir -p clients/psmithd-mac/.build/PsmithMac.app/Contents/Resources
	cp clients/psmithd-mac/AppBundle/Info.plist clients/psmithd-mac/.build/PsmithMac.app/Contents/Info.plist
	# Stamp the build's version identifier into the bundle plist —
	# the Settings sidebar footer reads PsmithBuildCommit at runtime.
	/usr/libexec/PlistBuddy -c "Add :PsmithBuildCommit string $(PSMITH_VERSION)" \
		clients/psmithd-mac/.build/PsmithMac.app/Contents/Info.plist
	cp clients/psmithd-mac/AppBundle/AppIcon.icns clients/psmithd-mac/.build/PsmithMac.app/Contents/Resources/AppIcon.icns
	# Per-theme Dock icons, swapped in at runtime (DockIconSync.swift).
	cp clients/psmithd-mac/AppBundle/AppIcon-*.png clients/psmithd-mac/.build/PsmithMac.app/Contents/Resources/
	cp clients/psmithd-mac/.build/debug/PsmithMac clients/psmithd-mac/.build/PsmithMac.app/Contents/MacOS/PsmithMac
	# SwiftPM resource bundles. The provider-logo SVGs moved to
	# PsmithUI/Resources/Logos/ as part of the iOS-share refactor —
	# the bundle is now PsmithSwift_PsmithUI.bundle (auto-named by SPM
	# from <package>_<target>). Goes inside Contents/Resources/ so the
	# .app stays a proper sealable bundle (unsealed root content
	# breaks codesign); `Bundle.psmithUI` (PsmithUI/Atomic/
	# ResourceBundle.swift) looks there first, because SwiftPM's own
	# accessor never does and would fall back to this checkout's
	# build directory by absolute path.
	if [ -e clients/psmithd-mac/.build/debug/PsmithSwift_PsmithUI.bundle ]; then \
		cp -R clients/psmithd-mac/.build/debug/PsmithSwift_PsmithUI.bundle \
			clients/psmithd-mac/.build/PsmithMac.app/Contents/Resources/PsmithSwift_PsmithUI.bundle; \
	fi
	# Ad-hoc re-sign with the Info.plist's bundle ID. The default SwiftPM
	# signature uses an auto-generated identifier ("PsmithMac-<hash>") which
	# doesn't match CFBundleIdentifier — the mismatch silently breaks
	# UNUserNotificationCenter (system has no idea which app the
	# permission grant belongs to). Re-signing with --identifier fixes it.
	codesign --force --deep --sign - --identifier dev.jdpedrie.PsmithMac \
		clients/psmithd-mac/.build/PsmithMac.app

mac-app-run: mac-app
	-pkill -x PsmithMac
	# Invoke the binary directly. `open clients/.../PsmithMac.app` is filtered
	# by Launch Services to whichever copy of the bundle id it has registered
	# (typically a /Applications install), which silently bypasses the freshly
	# built bundle here. Running the executable inside the freshly built
	# bundle wins regardless of LS state.
	clients/psmithd-mac/.build/PsmithMac.app/Contents/MacOS/PsmithMac &

# --- iOS ---

# Pinned simulator for the build/run loop. iPhone 17 Pro is the default
# device the iOS plan's snapshot harness will record against; switching
# requires touching one variable here.
IOS_SIMULATOR ?= iPhone 17 Pro
IOS_BUNDLE_ID := dev.jdpedrie.PsmithiOS
IOS_DERIVED_APP := clients/psmithd-ios/.build/Build/Products/Debug-iphonesimulator/PsmithiOS.app

# Regenerate the Xcode project from project.yml. xcodegen is the
# git-friendly source of truth — never hand-edit project.pbxproj.
ios-project:
	cd clients/psmithd-ios && xcodegen generate

# Convert provider-logo SVGs into matching PNGs so iOS — which can't
# decode raw SVG bytes from arbitrary file URLs — can render them via
# UIImage(named:in:with:). Mac keeps using the SVGs via NSImage. Idempotent.
logos-png:
	scripts/convert-svgs-to-pngs.sh

# Copy the provider-logo SVGs into the web client's embedded assets. The
# server binary can only embed files under its own package, so the web
# client carries a copy; server/web's logo test fails when the two differ.
logos-web:
	cp clients/PsmithSwift/Sources/PsmithUI/Resources/Logos/*.svg server/web/assets/logos/

# Regenerate the per-theme alternate app icons from the base icon. Run
# after changing AppIcon-1024.png or a theme's accent; the output is
# checked in, so ordinary builds don't need it.
app-icons:
	swift scripts/recolor-app-icon.swift

# Build the iOS app for the simulator. Pinned to a project-local
# DerivedData path so `make ios-app-run` can find the bundle without
# parsing xcodebuild's per-machine hash.
ios-build: ios-project logos-png
	xcodebuild \
		-project clients/psmithd-ios/PsmithiOS.xcodeproj \
		-scheme PsmithiOS \
		-configuration Debug \
		-destination 'platform=iOS Simulator,name=$(IOS_SIMULATOR),OS=latest' \
		-derivedDataPath clients/psmithd-ios/.build \
		build
	# Authoritative version stamp. The in-project "Stamp build commit"
	# phase covers incremental Xcode builds, but on a clean build the
	# build graph can order plist processing after it, losing the
	# stamp — so make-driven builds re-stamp the product here and
	# re-sign (preserving entitlements; a bare re-sign would strip
	# the HealthKit entitlement).
	/usr/libexec/PlistBuddy -c "Delete :PsmithBuildCommit" $(IOS_DERIVED_APP)/Info.plist 2>/dev/null || true
	/usr/libexec/PlistBuddy -c "Add :PsmithBuildCommit string $(PSMITH_VERSION)" $(IOS_DERIVED_APP)/Info.plist
	xcrun codesign -d --entitlements - --xml $(IOS_DERIVED_APP) > /tmp/psmith-ios-entitlements.plist 2>/dev/null || true
	if [ -s /tmp/psmith-ios-entitlements.plist ]; then \
		codesign --force --sign - --entitlements /tmp/psmith-ios-entitlements.plist $(IOS_DERIVED_APP); \
	else \
		codesign --force --sign - $(IOS_DERIVED_APP); \
	fi

# Build, boot the simulator, install the freshly-built bundle, and
# launch. The simulator stays open across runs so subsequent installs
# replace the existing bundle in place — the launched PID is the new
# binary every time.
# End-to-end iOS tests against a real psmithd on a fresh database.
ios-e2e: ios-project
	scripts/ios-e2e.sh

# The Mac app end to end: real psmithd, the fake model, offscreen windows.
mac-e2e:
	scripts/mac-e2e.sh

ios-app-run: ios-build
	xcrun simctl boot '$(IOS_SIMULATOR)' 2>/dev/null || true
	open -a Simulator
	xcrun simctl install booted $(IOS_DERIVED_APP)
	xcrun simctl launch booted $(IOS_BUNDLE_ID)
