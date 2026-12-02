BIN       := bin/prq
INSTALL   := $(HOME)/.local/bin/prq
PLIST     := $(HOME)/Library/LaunchAgents/com.prq.plist
LABEL     := com.prq
DOMAIN    := gui/$(shell id -u)
ADDR      ?= 127.0.0.1:7777
DEV_ADDR  ?= 127.0.0.1:7778

.PHONY: build run test install uninstall logs seed clean-dev verify shots sandbox-up sandbox-down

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
	sed 's|__HOME__|$(HOME)|g' launchd/com.prq.plist > $(PLIST)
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

# All checks: gofmt, vet, test, build, then a smoke test in a Docker sandbox.
verify:
	./scripts/verify.sh

# Screenshots of the dashboard from a seeded sandbox, saved to .shots/.
shots:
	./scripts/shots.sh

# Throwaway server in Docker with sample data. Prints its name and URL.
sandbox-up:
	./scripts/sandbox.sh up --seed

# Removes every sandbox.
sandbox-down:
	./scripts/sandbox.sh down
