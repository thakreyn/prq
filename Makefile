BIN       := bin/prq
INSTALL   := $(HOME)/.local/bin/prq
PLIST     := $(HOME)/Library/LaunchAgents/com.prq.plist
LABEL     := com.prq
DOMAIN    := gui/$(shell id -u)
ADDR      ?= 127.0.0.1:7777
DEV_ADDR  ?= 127.0.0.1:7778

# Stamp the git version into the binary even when GOFLAGS has -buildvcs=false.
# A copy without .git (such as a source archive) builds as before and reports dev.
BUILDVCS  := -buildvcs=$(if $(wildcard .git),true,auto)

.PHONY: build run test install uninstall logs seed clean-dev verify shots release

build:
	CGO_ENABLED=0 go build $(BUILDVCS) -o $(BIN) .

# Dev server: own port and ./dev.db, never touches ~/.prq.
run:
	go run . -addr $(DEV_ADDR) -db ./dev.db

test:
	go test ./...

install: build
	mkdir -p $(HOME)/.local/bin $(HOME)/.prq $(HOME)/Library/LaunchAgents
	cp $(BIN) $(INSTALL)
	@# The script reads PRQ_NAME from the environment. Do not pass it as a make
	@# variable here: make would expand any dollar sign inside the name.
	scripts/plist.sh $(PLIST)
	-launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null
	@# bootout returns before launchd has removed the old service, and bootstrap
	@# fails with "5: Input/output error" until it has. Wait up to 10 s.
	@for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do \
		launchctl print $(DOMAIN)/$(LABEL) >/dev/null 2>&1 || break; sleep 0.5; \
	done
	launchctl bootstrap $(DOMAIN) $(PLIST)
	@echo "prq installed; open http://$(ADDR)"

uninstall:
	-launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null
	rm -f $(PLIST) $(INSTALL)
	@echo "prq removed; data left in $(HOME)/.prq"

logs:
	tail -f $(HOME)/.prq/prq.log

# Seeds the dev server only.
seed:
	./scripts/seed.sh http://$(DEV_ADDR)

# Deletes the dev database. Stop make run first.
clean-dev:
	rm -f dev.db dev.db-wal dev.db-shm

# All checks: gofmt, vet, test (with the end-to-end tests in e2e/), build, a smoke test in a sandbox (Docker on your machine,
# a local process in cloud sessions), then the browser tests where Playwright and Chromium are available.
verify:
	./scripts/verify.sh

# Dashboard screenshots from a seeded sandbox, saved to .shots/.
shots:
	./scripts/shots.sh

# Release binaries in dist/, built from a clean checkout of a tag. Go stamps the
# tag into each binary, so prq -version reports it. See "Versions and releases"
# in the README for publishing and rolling back.
release:
	@tag=$$(git describe --tags --exact-match 2>/dev/null) || { echo "check out a release tag first, e.g. git checkout v0.1.0" >&2; exit 1; }; \
	[ -z "$$(git status --porcelain)" ] || { echo "the working tree has changes; commit or stash them first" >&2; exit 1; }; \
	mkdir -p dist; \
	for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -buildvcs=true -trimpath -o dist/prq-$$tag-$$os-$$arch . || exit 1; \
		got=$$(go version -m dist/prq-$$tag-$$os-$$arch | awk '$$1 == "mod" { print $$3 }'); \
		[ "$$got" = "$$tag" ] || { echo "the binary reports $$got, not $$tag: tags must be versions like v0.1.0 (v0.x or v1.x)" >&2; exit 1; }; \
	done; \
	ls -1 dist/prq-$$tag-*

