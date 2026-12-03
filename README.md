# prq

A local queue for the pull requests you have been asked to review.

prq is one Go binary. It serves a dashboard and a JSON API on `127.0.0.1:7777` and stores everything in a single SQLite file. Coding agents add PRs through the API; you move them along from the dashboard. Nothing leaves your machine. There is no account, no sync and no call to GitHub, GitLab or Bitbucket.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img alt="The prq dashboard: five PRs up next, three in progress split into Reviewing and Waiting on author, and two completed this week." src="docs/images/dashboard-light.png">
</picture>

## Why

Review requests come from Slack, email, standups and @-mentions across several hosts. prq keeps them in one ordered list, so the next review is always the top card, and it records how long each PR waited and how long each review took.

## Features

- **One queue for every host.** Takes GitHub, GitLab (including self-hosted) and Bitbucket links, and reads the repo and PR number from each.
- **Priority first, then age.** P0 (urgent) to P3 (low), oldest first within a priority.
- **A dashboard with no forms.** Pick, comment, resume, finish or drop a PR in one click. Press `P` to pick the head of the queue.
- **Built for agents.** Agents add and edit PRs through a small JSON API. The server serves its own reference at `/api/docs`, and the repo ships a Claude Code skill.
- **Analytics.** Press `A` for a page of how reviews went over the last 7, 30 or 90 days: how many you reviewed, how long PRs waited, review rounds, and who asks most. The same numbers are at `GET /api/analytics`.
- **Audit log and SQL.** Every write goes into an event log. Agents can run read-only SQL against the database to answer questions such as "what did I review last week?"
- **One file, no cgo.** A pure-Go SQLite driver means `go build` gives you a static binary.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/analytics-dark.png">
  <img alt="The prq analytics page for 30 days: headline numbers, PRs reviewed per day, where the time goes, breakdowns by priority, project and requester, and the reviewed PRs table." src="docs/images/analytics-light.png">
</picture>

## Requirements

- Go 1.26 or later
- macOS, if you want `make install` to run prq at login through launchd. The server itself runs anywhere Go does.

## Getting started

```bash
git clone https://github.com/thakreyn/prq.git
cd prq
make install
```

`make install` builds the binary, copies it to `~/.local/bin/prq`, and registers a launchd agent that starts prq at login and restarts it if it exits. Open http://127.0.0.1:7777.

To be greeted by name, double-click the greeting at the top of the dashboard, type your name and press Enter. It is saved in the database, so it survives restarts and reinstalls. Clearing it goes back to the install-time default below, or to no name.

You can also set a default when you install, for example on a fresh machine (launchd does not see your shell's variables). A name saved in the dashboard wins over it. Names are at most 80 characters; the install stops with a message otherwise.

```bash
PRQ_NAME="Ada Lovelace" make install
```

Check that it is running:

```bash
curl -s localhost:7777/api/health     # {"ok":true}
make logs                             # tails ~/.prq/prq.log
```

Or install just the binary with Go:

```bash
go install github.com/thakreyn/prq@latest
```

This puts `prq` in `$(go env GOBIN)` (default `~/go/bin`) and does not set up launchd.

Run `make install` again after you change the code; it reloads the service. `make uninstall` stops prq and removes the binary and plist but keeps your data in `~/.prq`.

To run it in the foreground instead:

```bash
make build
./bin/prq
```

| Flag | Default |
|---|---|
| `-addr` | `127.0.0.1:7777` |
| `-db` | `~/.prq/prq.db` |
| `-name` | `$PRQ_NAME`, or none. Default greeting name; an empty value falls back to `$PRQ_NAME`, and a name saved in the dashboard wins. |

## How a PR moves

```
queued ──pick──▶ reviewing ──comment──▶ waiting_on_author
                     ▲                          │
                     └─────────resume───────────┘

reviewing | waiting_on_author ──done──▶ done
queued | reviewing | waiting_on_author ──drop──▶ dropped
done | dropped ──reopen──▶ queued
```

## Using it from an agent

The repo ships a Claude Code skill at `skill/prq/SKILL.md`. Link it into your user skills once, so every session on the machine can use it:

```bash
ln -s "$PWD/skill/prq" ~/.claude/skills/prq
```

Because it is a link, edits to the skill in this repo take effect in new sessions. Then ask in plain words:

> Add https://github.com/acme/api/pull/481 to my queue, high priority, project storefront, tags backend and hotfix.

For other agents, point them at `docs/API.md`, or at http://127.0.0.1:7777/api/docs while the server runs. It lists every endpoint, the schema and sample SQL. The call an agent makes looks like this:

```bash
curl -s -X POST localhost:7777/api/prs -H 'Content-Type: application/json' -d '{
  "link": "https://github.com/acme/api/pull/481",
  "title": "Add rate limiter to ingest",
  "requester": "priya",
  "project": "storefront",
  "tags": ["backend", "hotfix"],
  "priority": 1
}'
```

For analysis, agents can send read-only SQL to `POST /api/query`, or open the file with `sqlite3 -readonly ~/.prq/prq.db`. Send writes through the API so the audit log stays complete.

## Security

prq has no authentication. It listens on `127.0.0.1` only, so other machines cannot reach it. Do not bind it to a public address.

## Development

```bash
make run          # dev server on :7778 against ./dev.db
make seed         # in another terminal: fills the dev server with sample PRs
make test         # go test ./...
make clean-dev    # stop make run first; deletes ./dev.db
```

The dev server has its own port and database, so these commands never touch the queue in `~/.prq`.

### Checks and screenshots

`make verify` needs Docker on your own machine; `make shots` also needs Chrome. In a Claude Code cloud session neither is needed for `make verify`, see below.

```bash
make verify       # gofmt, go vet, go test, build, then a smoke test in a sandbox
make shots        # dashboard screenshots, light and dark, in .shots/
```

`scripts/sandbox.sh` starts a throwaway prq built from the working tree. It has two modes:

- **docker** (default on your machine): a container with its database in memory, so it can never touch the real queue in `~/.prq`.
- **local** (default when `CLAUDE_CODE_REMOTE=true`, as in Claude Code cloud sessions): a plain process on a random port with its database in a temp dir. A cloud session is already a throwaway machine with no live queue, so Docker adds nothing. Local mode needs Go, `python3` and `curl`.

Set `PRQ_SANDBOX=docker` or `PRQ_SANDBOX=local` to override the choice. Agents use it through the `verify` and `see-ui` skills in `.claude/skills/`, and check features against `docs/feature-map.md`.

### Layout

```
main.go            flags and server start
internal/store/    SQLite, the state machine and the event log
internal/api/      HTTP handlers
web/static/        dashboard: plain HTML, CSS and JS, embedded in the binary
docs/API.md        API reference, also served at /api/docs
LICENSE            MIT license
docs/feature-map.md every feature and how to check it
launchd/           plist template used by make install
scripts/           sample data, sandbox, screenshots and checks
skill/prq/         Claude Code skill that teaches agents the API
.claude/skills/    skills for agents working on prq: verify, see-ui
```

## License

[MIT](LICENSE)
