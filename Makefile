BIN       := bin/prq
INSTALL   := $(HOME)/.local/bin/prq
PLIST     := $(HOME)/Library/LaunchAgents/com.prq.plist
LABEL     := com.prq
DOMAIN    := gui/$(shell id -u)
ADDR      ?= 127.0.0.1:7777
DEV_ADDR  ?= 127.0.0.1:7778
# Your name for the dashboard greeting. Read from the environment, e.g. PRQ_NAME=Ada make install.
PRQ_NAME  ?=

.PHONY: build run test install uninstall logs seed clean-dev verify shots

build:
	CGO_ENABLED=0 go build -o $(BIN) .

# Dev server: own port and ./dev.db, never touches ~/.prq.
run:
	go run . -addr $(DEV_ADDR) -db ./dev.db

test:
	go test ./...

install: build
	mkdir -p $(HOME)/.local/bin $(HOME)/.prq $(HOME)/Library/LaunchAgents
	cp $(BIN) $(INSTALL)
	sed -e 's|__HOME__|$(HOME)|g' -e 's|__NAME__|$(PRQ_NAME)|g' launchd/com.prq.plist > $(PLIST)
	-launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null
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

# All checks: gofmt, vet, test, build, then a smoke test in a sandbox (Docker on your machine, a local process in cloud sessions).
verify:
	./scripts/verify.sh

# Dashboard screenshots from a seeded sandbox, saved to .shots/.
shots:
	./scripts/shots.sh

