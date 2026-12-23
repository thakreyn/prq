# prq

A local queue for the pull requests you have been asked to review.

prq is one Go binary. It serves a dashboard and a JSON API on `127.0.0.1:7777` and stores everything in a single SQLite file. Coding agents add PRs through the API; you move them along from the dashboard. There is no account and no server but your own. prq never sends your data anywhere, and never changes anything outside its own database. Once a day it asks GitHub whether a newer prq has been released; see [Update check](#update-check). If you turn on [GitHub sync](#github-sync), which is off until you do, prq also reads your review requests from GitHub with your own token, adds them to the queue, and finishes PRs that are merged or closed. It only reads from GitHub; it never writes there.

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
- **GitHub sync, if you want it.** Off by default. Turn it on from the dashboard and PRs whose review is requested of you appear by themselves, and leave the queue when you approve them or when they are merged or closed. A small icon shows whether sync is working and how to fix it when it is not. See [GitHub sync](#github-sync).
- **Built for agents.** Agents add and edit PRs through a small JSON API. The server serves its own reference at `/api/docs`, and the repo ships a Claude Code skill.
- **Analytics.** Press `A` for a page of how reviews went over the last 7, 30 or 90 days: how many you reviewed, how long PRs waited, review rounds, and who asks most. The same numbers are at `GET /api/analytics`.
- **Knows when to update.** Once a day prq asks GitHub for its latest release, and an icon in the header links to the release notes when there is a newer one. One switch turns it off. See [Update check](#update-check).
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
curl -s localhost:7777/api/health     # {"ok":true,"version":"v0.1.0"}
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
| `-version` | Prints the version and exits. |
| `-sync` | Off, or `$PRQ_SYNC` (`on`/`off`). Whether [GitHub sync](#github-sync) is on until you choose in the dashboard; the dashboard's choice wins. |
| `-github-token-cmd` | `gh auth token`. The command that prints a GitHub token. `make install` records the full path of `gh` here. |
| `-sync-interval` | `2m`. Time between syncs; at least `30s`. |
| `-update-check` | On, or `$PRQ_UPDATE_CHECK` (`on`/`off`). `false` means prq never checks for a new release, whatever is saved; see [Update check](#update-check). |

Environment variables: `PRQ_NAME` (greeting), `PRQ_SYNC` (sync default), `PRQ_UPDATE_CHECK` (`off` never checks for updates), `PRQ_GITHUB_TOKEN` (a token to use instead of the command, for running in the foreground; never put it in the plist). `PRQ_GITHUB_URL` and `PRQ_UPDATE_URL` point sync and the update check at another server and exist only for prq's own tests.

Subcommand: `prq sync check` checks the GitHub token and prints the fix; see [Checking from the terminal](#checking-from-the-terminal).

## Versions and releases

Releases are git tags such as `v0.1.0`, with [semantic versioning](https://semver.org). Before 1.0, a minor bump (`v0.2.0`) may change the API or the database; a patch bump (`v0.1.1`) only fixes bugs. Each release on the [releases page](https://github.com/thakreyn/prq/releases) has notes on what changed, how to install and how to roll back, and prebuilt binaries for macOS and Linux.

To see which version you are running:

```bash
prq -version                          # prq v0.1.0
curl -s localhost:7777/api/health     # {"ok":true,"version":"v0.1.0","update":{...}}
```

Go writes the version into the binary when it builds from git. A build at a tag reports the tag. A build between tags reports a pseudo-version such as `v0.1.1-0.20261207120000-abc123def456`, with `+dirty` if there were uncommitted changes. `go run` and builds without git report `dev`.

### Update check

About a minute after it starts, and then once a day, prq asks GitHub for its latest release (`GET https://api.github.com/repos/thakreyn/prq/releases/latest`). When that release is newer than the one running, an arrow icon appears in the dashboard header, before the analytics icon; it links to the release notes. The server log says so too, once per new release.

The request has no token, no cookies and nothing from your queue. All it tells GitHub is what any web request does, your IP address, plus prq's version in the `User-Agent` header. The answer is saved in the database, so restarting prq does not ask again; a repeat check sends the saved `ETag`, so an unchanged answer costs GitHub nothing. If GitHub can't be reached, prq logs it and tries again six hours later. Builds that report `dev` never check.

`GET /api/health` and `GET /api/summary` report what is known in an `update` block: `{"enabled": true, "current": "v0.3.0", "latest": "v0.4.0", "url": "https://github.com/thakreyn/prq/releases/tag/v0.4.0", "available": true, "checked_at": "..."}`.

To turn it off and keep it off across restarts and reinstalls:

```bash
curl -s -X PUT localhost:7777/api/config -d '{"update_check": false}'
```

`{"update_check": true}` turns it back on. To make sure prq never checks, not even once before you can switch it off, start it with `-update-check=false` or `PRQ_UPDATE_CHECK=off`; then saving `true` is refused. For the launchd service, which does not see your shell's variables, install with the variable set, and it is recorded in the plist:

```bash
PRQ_UPDATE_CHECK=off make install
```

The plist then sets `PRQ_UPDATE_CHECK=off` in launchd's environment for prq, not a flag, so a binary rollback to a version without the update check still starts. prq only tells you about a release; it never downloads or installs one. To install it, see [Updating](#updating).

### Updating

When the arrow icon appears, click it and read the release notes first: before 1.0, a minor release can change the API or the database. Then install the version it names (here `v0.4.0`) the way you installed prq.

From a clone, set up with `make install`:

```bash
cd prq                     # your clone
git fetch --tags
git checkout v0.4.0
make install
```

`make install` replaces the binary and restarts the service. Your queue in `~/.prq` and your settings (name, sync, update check) are kept. The new version already knows the latest release, so the icon goes away at the dashboard's next refresh, within about 10 seconds.

From a downloaded binary, replace it and restart, as in [Installing a specific version](#installing-a-specific-version). With Go only, `go install github.com/thakreyn/prq@latest`.

If the new version gives you trouble, see [Rolling back](#rolling-back).

### Installing a specific version

From source, check out the tag and install as usual:

```bash
git fetch --tags
git checkout v0.1.0
make install
```

Or download the binary for your machine from the release: `darwin-arm64` for Apple silicon Macs, `darwin-amd64` for Intel Macs, `linux-amd64` or `linux-arm64` for Linux. macOS blocks binaries downloaded in a browser, so download with `curl -LO`, or run `xattr -d com.apple.quarantine` on the downloaded file. On a Mac set up with `make install`, replace the installed binary and restart the service:

```bash
chmod +x prq-v0.1.0-darwin-arm64
mv prq-v0.1.0-darwin-arm64 ~/.local/bin/prq
launchctl kickstart -k gui/$(id -u)/com.prq
```

On Linux, `chmod +x` the file, put it wherever you run prq from, and restart it.

With Go, `go install github.com/thakreyn/prq@v0.1.0` builds that version into `$(go env GOBIN)` (default `~/go/bin`). It does not touch the binary that launchd runs from `~/.local/bin/prq`, so use one of the ways above for an installed service.

### Rolling back

Install the previous version from source or as a binary, as above. Your data stays in `~/.prq` and is not touched.

Releases follow one rule for the database so that rolling back is safe: they only add to it. New columns allow empty values or have a default, and nothing is renamed or removed, so an older binary keeps working on the newer database. A release that changes the database also saves a copy of it first, named after the schema version (for example `~/.prq/prq.db.bak-v1`), and its release notes say so. If something still goes wrong after rolling back, stop prq (`make uninstall`), copy that backup over `~/.prq/prq.db`, and install the older version again.

The release with GitHub sync (v0.2.0) is the first to change the database. On its first start it copies a database that holds PRs to `~/.prq/prq.db.bak-v1`, then adds three columns to `prs` (`remote_id`, `last_review_sha`, `synced_at`), a `sync_runs` table, and sets the schema version to 1. If the copy cannot be written (a full disk, a read-only folder), prq does not start and says why; nothing is changed. v0.1.0 keeps working on the migrated database: it ignores the new columns and table, and PRs added by sync show up in it like any other. Your sync on/off choice stays saved for when you upgrade again.

### Publishing a release

1. Tag the commit on `main` and push the tag:

   ```bash
   git tag v0.1.0
   git push origin v0.1.0
   ```

2. Build the binaries from a clean checkout of the tag. `make release` refuses anything else.

   ```bash
   make release      # dist/prq-v0.1.0-{darwin,linux}-{arm64,amd64}
   ```

3. Create the release on GitHub from the tag, attach the files in `dist/`, and fill in the notes from `docs/release-notes.md`. With the GitHub CLI:

   ```bash
   gh release create v0.1.0 dist/prq-v0.1.0-* --title v0.1.0 --notes-file notes.md
   ```

Stay on `v0.x` or `v1.x`. Go only accepts a `v2` or later tag if the module path in `go.mod` ends in `/v2`.

## How a PR moves

```
queued ──pick──▶ reviewing ──comment──▶ waiting_on_author
                     ▲                          │
                     └─────────resume───────────┘

reviewing | waiting_on_author ──done──▶ done
queued | reviewing | waiting_on_author ──drop──▶ dropped
reviewing | waiting_on_author ──requeue──▶ queued
done | dropped ──reopen──▶ queued
```

On the dashboard, `requeue` is **Back to queue** in a card's `⋯` menu. Dropped PRs from the last 30 days are listed under the completed ones; their `⋯` menu, like a completed PR's, puts them back in the queue, in review or waiting on the author.

Every move is recorded as an event. With [GitHub sync](#github-sync) on, sync makes some of these moves too: it adds PRs (an `added` event), moves them as you review on GitHub and as your review is requested again, moves them to `done` when you approve them, and to `done` or `dropped` when they are merged or closed on GitHub (picking a queued PR first if you had reviewed it). Events made by sync carry `"source": "github"` in their `data`, so the log and analytics can tell them from your clicks. Sync only makes moves the state machine allows, and never undoes one of yours: it acts only on GitHub changes newer than its last look at the PR.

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

## GitHub sync

Sync keeps the queue in step with GitHub, so you don't have to add review requests by hand. It is **off until you turn it on**.

### Turning it on

1. Install the [GitHub CLI](https://cli.github.com) and log in: `brew install gh`, then `gh auth login`. Read access is enough: the classic `repo` scope for private repositories, or a fine-grained token with *Pull requests: Read*.
2. Run `make install` again (after installing `gh`), so the launchd plist records where `gh` is. launchd starts prq with no `PATH`, so it would not find `gh` otherwise.
3. Check it: `~/.local/bin/prq sync check` should print `GitHub sync check: ok (ok)` and your GitHub login. If not, it prints the command that fixes it.
4. Hover the sync icon at the end of the stats line on the dashboard and switch it **On**. prq syncs at once, then every 2 minutes.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/sync-ok-dark.png">
  <img alt="The sync popover on the dashboard: GitHub sync switched on, 'Up to date with GitHub.', 'Synced just now · 6 tracked', and Learn more and Sync now." src="docs/images/sync-ok-light.png" width="600">
</picture>

The choice is saved in the database, like the greeting name, so it survives restarts and reinstalls. `-sync` or `PRQ_SYNC=on` sets the default for a fresh database; a choice made in the dashboard wins over them. To check the setup from the terminal, run `prq sync check`.

### The token

prq runs `gh auth token` (or the command given with `-github-token-cmd`) to get a token, and keeps it in memory only. It runs the command on the first sync, when you press Retry, and after GitHub rejects the token, so `gh auth login` or `gh auth refresh` followed by Retry is enough; no restart. For running in the foreground you can set `PRQ_GITHUB_TOKEN` instead.

The token is **never written to the database** (agents can read all of it through `POST /api/query`), **never written to the launchd plist** (it is readable by every user on the machine), and never logged. Errors saved in `sync_runs.error` and the log never include it or any request header. Do not run `PRQ_GITHUB_TOKEN=... make install`: the plist script does not record it, by design.

### What it does

On each sync, prq sends one GraphQL request to `https://api.github.com/graphql` (a few more for very large queues). It reads:

- your login and how much of the hourly rate limit is left;
- open pull requests with `review-requested:@me` (in unarchived repositories, oldest first, up to 250): for each, its URL, title, author, state, timestamps, the reviews on it (with their summaries, and for the most recent ones whether they only reply in existing threads) and when review requests were made or removed;
- the same fields for the GitHub PRs already in your queue that are still open in prq, or that your approval finished in the last 14 days.

Then:

| On GitHub | In prq |
|---|---|
| Your review is requested on a PR not in the queue | Added as `queued`, P2, with title, repo, number and author. `created_at` is when your review was requested, so waits start then. |
| You approve, with or without a comment | `done` (picked first if it was still queued). It does not wait for the merge. |
| You comment or request changes | `waiting_on_author` (picked first if it was still queued) |
| You request changes after approving | `waiting_on_author` (reopened and picked first), for 14 days after the approval |
| Your review is requested again | `reviewing` (resumed), if it was waiting on the author |
| Your review request is removed before you reviewed | `dropped`, if it was still queued |
| Your review is requested again on a PR that is `done` or `dropped` in prq | `queued` (reopened) |
| A PR you reviewed but did not approve is merged or closed | `done` (picked first if it was still queued) |
| A PR you did not review is merged or closed | `dropped` |

Your approval finishes the PR, so prq does not record the merge, and later comments, pushes or a dismissed approval do not bring it back. For 14 days prq keeps reading the PR and, while it is open on GitHub, brings it back if you request changes or your review is requested again. After that, or if you marked the PR done yourself, only a new review request that names you brings it back, and one you answer before the next sync is missed.

A push alone does not move a PR: only a new review request does. Draft (pending) reviews, dismissed reviews and replies in review threads move nothing, and neither do reviews on PRs you wrote. A review with no summary and only line comments ("Add single comment") counts as a review. Only a request that names you counts. A request to a team never moves a PR: prq cannot tell which teams you are on, and code owner rules add teams by themselves. A PR you are asked to review only through a team is still added and closed as above.

PRs you added by hand are matched by host, repository (ignoring case) and number, not by link, so a `…/pull/481/files` link is not added twice. Moves are logged with `"source": "github"` and a `github_event` that says why.

If you move a PR yourself, sync leaves it alone. It only acts on GitHub changes after both its last look at the PR and your last move of it (a pick, comment, resume, done, drop, requeue or reopen, from the dashboard or an agent). A merge or close is the exception: it counts even if you moved the PR since, unless that move was a reopen. So if you resume a PR by hand right after reviewing, the next sync does not move it back; a finished PR you put back in the queue stays there, even if it has been merged; and a PR you drop while it is still requested is only reopened for a request made after you dropped it. An open PR that sync sees for the first time, or that you added by hand, starts from what GitHub shows then: its earlier reviews are history and move nothing. A done or dropped PR is reopened only for a request made after your last move of it, also the first time sync sees it.

Sync compares the time of your last move, from this computer's clock, with times from GitHub. If the clock is wrong by some seconds, a GitHub change made within those seconds of your move can be ignored or counted. Keep the clock set automatically, as macOS does by default.

Times in the review analytics come from when sync saw a change, not from GitHub. A PR you review entirely on GitHub is picked and commented (or, if you approve, picked and done) in the same sync, so that round shows a review time of zero.

Sync does **not** set priorities, write anything to GitHub, or sync GitLab or Bitbucket. Those may come later ([#12](https://github.com/thakreyn/prq/issues/12)).

### Rate use

About 30 requests an hour, each a small GraphQL query, against GitHub's limit of 5,000 points an hour. A sync where nothing changed writes nothing to the database. After an error prq backs off (2, 4, 8 … up to 30 minutes) and waits for GitHub's rate-limit reset or `Retry-After`; Retry does not skip that wait.

### The status icon

The icon after the analytics icon shows the state with a coloured dot: **green** syncing, **amber** needs attention but still partly working, **red** stopped, **no dot** (dimmed) off or not set up. Hover it, or Tab to it, for a popover with the message, the fix, the on/off switch, and **Retry** (**Sync now** when all is well).

| Code | Dot | What it means | Fix |
|---|---|---|---|
| `ok` | green | Up to date. The popover shows when it last synced, how many PRs it tracks and how many the last sync added. | Nothing |
| `disabled` | none | Sync is off. | The switch |
| `no_token` | none | The token command gave no token. | `gh auth login`, then Retry |
| `gh_missing` | none | `gh` was not found; under launchd this is usually `PATH`. | `brew install gh`, then `make install` again so the plist records where `gh` is |
| `token_invalid` | red | GitHub rejected the token (expired or revoked). | `gh auth refresh`, then Retry |
| `sso_required` | amber | An organization needs SSO approval for the token; other organizations still sync. | Open the link to authorize the token |
| `no_access` | amber | The token can't read some pull requests, usually private repositories. | `gh auth refresh -s repo`, then Retry |
| `rate_limited` | amber | GitHub's rate limit is used up; paused until the time shown. | Nothing; it resumes by itself |
| `offline` | amber | GitHub could not be reached; retrying with backoff. | Check your connection, or Retry |

With `PRQ_GITHUB_TOKEN`, `token_invalid` and `no_access` say to replace that token instead of offering a `gh` command. The same status is at `GET /api/sync`; see [docs/API.md](docs/API.md#github-sync).

### Checking from the terminal

```bash
prq sync check
```

It reads the token the same way the server does, asks GitHub who you are and how much rate limit is left, and prints the result and the fix. It exits 0 when sync would work and 1 otherwise, and writes nothing. Pass the same flags as the server if you changed them, for example `prq sync check -github-token-cmd "/opt/homebrew/bin/gh auth token"`.

```
GitHub sync check: problem (token_invalid)
The GitHub token has expired or been revoked.
Fix: run   gh auth refresh
More help: https://github.com/thakreyn/prq#github-sync
```

### Turning it off

Switch it **Off** in the popover. Requests to GitHub stop at once, including one in progress; no restart. PRs sync added stay in the queue. To keep it off on a fresh database, don't pass `-sync`. To be sure it never runs, also leave `gh` uninstalled or logged out: with no token prq makes no request.

## Security

prq has no authentication. It listens on `127.0.0.1` only, so other machines cannot reach it. Do not bind it to a public address.

prq never sends your queue, comments, names or any other data anywhere. Its only outgoing requests are these:

- The [update check](#update-check): once a day, one request without a token to GitHub's latest-release endpoint for prq. Turn it off with `{"update_check": false}`, or never make it with `-update-check=false`.
- [GitHub sync](#github-sync), if you turn it on.

With GitHub sync off (the default) and the update check off, prq makes no outgoing network requests. With sync on, its only requests are the read-only GraphQL queries to `api.github.com` described in [What it does](#what-it-does), sent with your token; prq sends GitHub nothing but those queries, and never writes to GitHub. The token lives in memory only; see [The token](#the-token).

## Development

```bash
make run          # dev server on :7778 against ./dev.db
make seed         # in another terminal: fills the dev server with sample PRs
make test         # go test ./... (unit and end-to-end tests)
make clean-dev    # stop make run first; deletes ./dev.db
```

The dev server has its own port and database, so these commands never touch the queue in `~/.prq`.

### Checks and screenshots

`make verify` needs Docker on your own machine; `make shots` also needs Chrome. In a Claude Code cloud session neither is needed for `make verify`, see below.

```bash
make verify       # gofmt, go vet, go test, build, smoke test in a sandbox, browser tests
make shots        # dashboard screenshots, light and dark, in .shots/
```

### End-to-end tests

None of them talk to the real GitHub: they use a fake one in `internal/fakegithub`.

```bash
go test ./e2e                 # sync through the HTTP API, and migration from v0.1.0
go test -short ./e2e          # skip the migration test
scripts/browser.sh            # the sync icon and popover in Chromium
```

- `e2e/sync_test.go` runs the real store, sync engine and API against the fake GitHub: turn sync on, a review request is added, picked, reviewed and merged to `done`, an approval moves another to `done` on its own, another closed to `dropped`, and a missing token shows in `/api/sync`.
- `e2e/migrate_test.go` builds v0.1.0 from its git tag and the working tree, fills a database with v0.1.0, opens it with the new binary (backup, data intact, new columns, a sync), then runs v0.1.0 on it again. It skips when the tag is not available (`git fetch --tags`).
- `scripts/browser.sh` starts the fake GitHub and a sandbox synced with it (`scripts/sandbox.sh up --github URL`, local mode only), and runs `scripts/browser.js` with Playwright: icon colours, hover and keyboard opening, toggling from the keyboard, Escape. It needs `node` with the `playwright` package and its Chromium (`NODE_PATH` if installed elsewhere); without them it prints SKIP and `make verify` carries on. Set `PRQ_BROWSER=required` to make that a failure. It never installs anything.

`scripts/sandbox.sh` starts a throwaway prq built from the working tree. It has two modes:

- **docker** (default on your machine): a container with its database in memory, so it can never touch the real queue in `~/.prq`.
- **local** (default when `CLAUDE_CODE_REMOTE=true`, as in Claude Code cloud sessions): a plain process on a random port with its database in a temp dir. A cloud session is already a throwaway machine with no live queue, so Docker adds nothing. Local mode needs Go, `python3` and `curl`.

Set `PRQ_SANDBOX=docker` or `PRQ_SANDBOX=local` to override the choice. Agents use it through the `verify` and `see-ui` skills in `.claude/skills/`, and check features against `docs/feature-map.md`.

### Layout

```
main.go            flags, server start and prq sync check
syncwire.go        sync settings from flags and environment, prq sync check
internal/store/    SQLite, the state machine, the event log and the migration
internal/ghsync/   GitHub sync engine: polling, token lookup, status codes
internal/syncstore/ connects ghsync to the store
internal/fakegithub/ a fake GitHub API for tests (never used by prq itself)
internal/api/      HTTP handlers
e2e/               end-to-end tests
web/static/        dashboard: plain HTML, CSS and JS, embedded in the binary
docs/API.md        API reference, also served at /api/docs
LICENSE            MIT license
docs/feature-map.md every feature and how to check it
docs/release-notes.md template for GitHub release notes
launchd/           plist template used by make install
scripts/           sample data, sandbox, screenshots, browser tests and checks
skill/prq/         Claude Code skill that teaches agents the API
.claude/skills/    skills for agents working on prq: verify, see-ui
```

## License

[MIT](LICENSE)
