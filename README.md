# prq

A local queue for the pull requests I review. One Go binary serves a dashboard and a JSON API on `127.0.0.1:7777`, and keeps everything in SQLite at `~/.prq/prq.db`.

- Agents add and edit PRs through the API. The dashboard has no forms.
- The dashboard moves PRs between states and changes priority.
- Every write lands in an audit log that agents can query with SQL.

Nothing leaves the machine. There is no auth, no remote and no call to GitHub.

## Quick start

```bash
make build        # builds ./bin/prq
make run          # dev server on :7778 against ./dev.db
make seed         # in another terminal: fills the dev server with sample PRs
make clean-dev    # stop make run first; deletes ./dev.db
```

Open http://127.0.0.1:7778. The dev server uses its own port and database, so `make run`, `make seed` and `make clean-dev` never touch the real queue in `~/.prq`.

Flags:

| Flag | Default |
|---|---|
| `-addr` | `127.0.0.1:7777` |
| `-db` | `~/.prq/prq.db` |

## Run in the background (launchd)

```bash
make install      # builds, copies to ~/.local/bin/prq, starts it at login
make logs         # tails ~/.prq/prq.log
make uninstall    # stops it and removes the binary and plist; keeps ~/.prq
```

`make install` writes `~/Library/LaunchAgents/com.prq.plist` and loads it with `launchctl`. launchd starts prq at login and restarts it if it exits. Run `make install` again after you change the code; it reloads the service.

Check it by hand:

```bash
launchctl print gui/$(id -u)/com.prq | head   # state = running
curl -s localhost:7777/api/health             # {"ok":true}
```

## How a PR moves

```
queued ──pick──▶ reviewing ──comment──▶ waiting_on_author
                     ▲                          │
                     └─────────resume───────────┘

reviewing | waiting_on_author ──done──▶ done
queued | reviewing | waiting_on_author ──drop──▶ dropped
done | dropped ──reopen──▶ queued
```

The queue sorts by priority (0 urgent to 3 low), then oldest first.

## Using it from an agent

The repo ships a Claude Code skill at `skill/prq/SKILL.md`, linked into user skills so every session on this machine can use the API. Set up the link once:

```bash
ln -s "$PWD/skill/prq" ~/.claude/skills/prq
```

Edit the skill here; the link means sessions pick up changes. Ask in plain words: "add https://github.com/acme/api/pull/481 to my queue, high priority, project costwise". For other agents, point them at `docs/API.md`, or at `http://127.0.0.1:7777/api/docs` while the server runs. It lists every endpoint, the schema and sample SQL.

A prompt that works:

> Add this PR to my prq queue (API docs at http://127.0.0.1:7777/api/docs): https://github.com/acme/api/pull/481, requested by Priya, project costwise, high priority, tags backend and hotfix.

The call the agent makes:

```bash
curl -s -X POST localhost:7777/api/prs -H 'Content-Type: application/json' -d '{
  "link": "https://github.com/acme/api/pull/481",
  "title": "Add rate limiter to ingest",
  "requester": "priya",
  "project": "costwise",
  "tags": ["backend", "hotfix"],
  "priority": 1
}'
```

For analysis, agents can run read-only SQL through `POST /api/query`, or open the file directly with `sqlite3 -readonly ~/.prq/prq.db`. Writes should go through the API so the audit log stays complete.

## Layout

```
main.go            flags, server start
internal/          store (SQLite, state machine, events) and HTTP handlers
web/static/        dashboard: plain HTML, CSS and JS, embedded in the binary
docs/API.md        API reference, also served at /api/docs
launchd/           plist template used by make install
scripts/seed.sh    sample data
skill/prq/         Claude Code skill that teaches agents the API
```

## Tests

```bash
make test
```
