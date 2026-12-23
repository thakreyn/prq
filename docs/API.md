# prq API

prq tracks the pull requests waiting for my review. It runs on this machine only.

- Base URL: `http://127.0.0.1:7777`
- No auth.
- Requests and responses are JSON (`Content-Type: application/json`).
- Timestamps are RFC 3339 in UTC, e.g. `2026-10-31T09:30:00Z`.
- Errors come back as `{"error": "message"}` with status 400 (bad input), 404 (not found) or 409 (conflict, such as a duplicate link or a move the state machine forbids).
- This file is also served at `GET /api/docs`.

## Model

### PR

```json
{
  "id": 12,
  "link": "https://github.com/acme/api/pull/481",
  "repo": "acme/api",
  "number": 481,
  "title": "Add rate limiter to ingest",
  "requester": "priya",
  "project": "storefront",
  "tags": ["backend", "hotfix"],
  "priority": 1,
  "status": "queued",
  "created_at": "2026-10-31T09:30:00Z",
  "updated_at": "2026-10-31T09:30:00Z",
  "picked_at": null,
  "closed_at": null,
  "remote_id": null,
  "last_review_sha": null,
  "synced_at": null
}
```

| Field | Notes |
|---|---|
| `link` | Required. Unique across all PRs. |
| `repo`, `number` | Parsed from GitHub, GitLab and Bitbucket links. Send them yourself to override, or for other hosts. `number` may be `null`. |
| `title`, `requester` | Free text. Default `""`. |
| `project` | Project name or `null`. Created on first use. |
| `tags` | Tag names. Created on first use. |
| `priority` | Integer: `0` urgent, `1` high, `2` normal (default), `3` low. |
| `status` | `queued`, `reviewing`, `waiting_on_author`, `done`, `dropped`. |
| `picked_at` | First time the PR moved to `reviewing`. Cleared on `requeue`, so the next pick sets it again; otherwise set once. |
| `closed_at` | Time the PR moved to `done` or `dropped`. Cleared on `reopen`. |
| `remote_id` | GitHub's node ID for the PR, set by [GitHub sync](#github-sync). `null` for PRs sync has not seen. |
| `last_review_sha` | Head commit of the PR at my latest review on GitHub, as sync last saw it. `null` until sync sees a review. |
| `synced_at` | A GitHub time: the PR's last update on GitHub that sync has handled. Sync only acts on changes after it, so it never undoes a move you made. Not a local clock time. `null` for PRs sync has not handled. |

Project and tag names are case-insensitive: `Storefront` and `storefront` are the same project. The name keeps the casing of first use.

### States

```
queued ──pick──▶ reviewing ──comment──▶ waiting_on_author
                     ▲                          │
                     └─────────resume───────────┘

reviewing | waiting_on_author ──done──▶ done
queued | reviewing | waiting_on_author ──drop──▶ dropped
reviewing | waiting_on_author ──requeue──▶ queued
done | dropped ──reopen──▶ queued
```

- `queued`: waiting for me.
- `reviewing`: I am reviewing it now.
- `waiting_on_author`: I left comments; the author has to act.
- `done`: approved or merged. Counts toward throughput.
- `dropped`: closed without a review (abandoned, reassigned). Kept out of throughput.

Any other move returns 409.

The queue order is `priority` ascending, then `created_at` ascending.

### Project

```json
{ "id": 3, "name": "storefront", "type": "client", "created_at": "...", "open_count": 4 }
```

`type` is one of `internal`, `client`, `personal`, `experimental`. Default `client`. `open_count` counts PRs in `queued`, `reviewing` or `waiting_on_author`.

### Tag

```json
{ "id": 7, "name": "hotfix", "description": "", "created_at": "..." }
```

### Event

Every write to a PR records one or more events. They form the audit log used for analysis.

```json
{
  "id": 88,
  "pr_id": 12,
  "type": "picked",
  "from_status": "queued",
  "to_status": "reviewing",
  "data": {},
  "note": "",
  "created_at": "2026-10-31T11:02:00Z"
}
```

| `type` | When | `data` |
|---|---|---|
| `added` | PR created | the full PR as created |
| `picked` | `pick` | `{}` |
| `commented` | `comment` | `{}` |
| `resumed` | `resume` | `{}` |
| `done` | `done` | `{}` |
| `dropped` | `drop` | `{}` |
| `requeued` | `requeue` | `{}` |
| `reopened` | `reopen` | `{}` |
| `priority_changed` | priority changed by `PATCH` | `{"from": 2, "to": 0}` |
| `updated` | any other field changed by `PATCH` | `{"<field>": {"from": ..., "to": ...}}` |

`from_status` and `to_status` are set on state moves and `null` otherwise. `note` holds the optional `note` sent with the request.

Events made by [GitHub sync](#github-sync) rather than a person carry `"source": "github"` in `data`, so the audit log and queries can tell synced moves from clicks. An `added` event from sync holds the PR plus `"source": "github"`. Every move sync makes holds `"source": "github"`, a `github_event` that says what happened on GitHub, and `github_at`, when it happened there. For example, `{"source": "github", "github_event": "review_approved", "github_at": "2026-12-07T09:30:00Z"}`. `github_event` is one of:

| `github_event` | Moves |
|---|---|
| `review_commented` | `picked` (if queued), then `commented` |
| `review_changes_requested` | `picked` (if queued), then `commented`; or, within 14 days of my approval, `reopened`, `picked`, then `commented` |
| `review_approved` | `picked` (if queued), then `done` |
| `rerequested` | `resumed` from `waiting_on_author`, or `reopened` from `done` or `dropped` |
| `request_removed` | `dropped` from `queued` |
| `merged`, `closed` | `picked` (if queued and reviewed), then `done`; or `dropped` |

A move made because a PR was merged or closed also holds `github_state` (`merged` or `closed`), as it did before `github_event` existed. A PR that I approved is `done` from the approval, so its `done` event has no `github_state` and its merge is not recorded. When sync picks a queued PR on the way, the `picked` event carries the same data as the move that follows it.

```sql
SELECT * FROM events WHERE json_extract(data, '$.source') = 'github';
```

## Endpoints

### PRs

#### `POST /api/prs` - add a PR to the queue

```bash
curl -s -X POST localhost:7777/api/prs -H 'Content-Type: application/json' -d '{
  "link": "https://github.com/acme/api/pull/481",
  "title": "Add rate limiter to ingest",
  "requester": "priya",
  "project": "storefront",
  "project_type": "client",
  "tags": ["backend", "hotfix"],
  "priority": 1,
  "note": "asked on Slack"
}'
```

Only `link` is required. `project_type` applies only when this call creates the project. Returns `201` with the PR. If the link already exists, returns `409` with `{"error": "...", "pr": <existing PR>}`.

#### `GET /api/prs` - list PRs

Query parameters, all optional:

| Param | Example | Meaning |
|---|---|---|
| `status` | `queued,reviewing` | Comma-separated statuses. Default: all. |
| `project` | `storefront` | Project name. |
| `tag` | `hotfix` | Tag name. |
| `closed_since` | `2026-10-27T00:00:00Z` | Only PRs with `closed_at` at or after this time. |

Returns `{"prs": [...]}` in queue order (`priority`, then `created_at`).

#### `GET /api/prs/{id}`

Returns the PR, or 404.

#### `PATCH /api/prs/{id}` - edit fields

Send only the fields to change: `link`, `repo`, `number`, `title`, `requester`, `project` (`null` or `""` clears it), `project_type`, `tags` (replaces the whole list), `priority`, `note`. Status cannot be changed here; use the state endpoints.

```bash
curl -s -X PATCH localhost:7777/api/prs/12 -H 'Content-Type: application/json' -d '{"priority": 0}'
```

Returns the updated PR.

#### `DELETE /api/prs/{id}`

Removes a PR added by mistake, along with its events. Returns `204`. Use `drop` for real PRs you won't review, so the history stays.

#### `POST /api/prs/{id}/{action}` - move a PR

`action` is one of `pick`, `comment`, `resume`, `done`, `drop`, `requeue`, `reopen`. The body is optional: `{"note": "..."}`.

```bash
curl -s -X POST localhost:7777/api/prs/12/pick
curl -s -X POST localhost:7777/api/prs/12/comment -H 'Content-Type: application/json' -d '{"note": "3 blocking comments"}'
```

Returns the updated PR, or 409 if the move is not allowed from the current status.

#### `POST /api/prs/pick-next`

Picks the PR at the head of the queue. Optional `?project=name` limits it to one project. Returns the picked PR, or 404 if the queue is empty.

### Projects and tags

| Method and path | Body | Returns |
|---|---|---|
| `GET /api/projects` | | `{"projects": [...]}` sorted by name |
| `POST /api/projects` | `{"name", "type"}` | `201` project; `409` if the name exists |
| `PATCH /api/projects/{id}` | `{"name"?, "type"?}` | project |
| `GET /api/tags` | | `{"tags": [...]}` sorted by name |
| `POST /api/tags` | `{"name", "description"}` | `201` tag; `409` if the name exists |
| `PATCH /api/tags/{id}` | `{"name"?, "description"?}` | tag |

### Events

#### `GET /api/events`

| Param | Meaning |
|---|---|
| `pr_id` | One PR. |
| `type` | Comma-separated event types. |
| `since`, `until` | RFC 3339 bounds on `created_at`. |
| `limit` | Default 500, max 5000. |

Returns `{"events": [...]}`, newest first.

### Summary

#### `GET /api/summary`

The numbers behind the dashboard header. Optional `?project=name`.

```json
{
  "queued": 4,
  "reviewing": 1,
  "waiting_on_author": 2,
  "done_this_week": 7,
  "week_start": "2026-10-26T18:30:00Z",
  "median_wait_seconds": 18000,
  "median_review_seconds": 5400,
  "sync": { "enabled": true, "state": "ok", "code": "ok", "message": "...", "last_run": "...", "next_run": "...", "tracked": 12, "added": 1 },
  "update": { "enabled": true, "current": "v0.3.0", "latest": "v0.4.0", "url": "https://github.com/thakreyn/prq/releases/tag/v0.4.0", "available": true, "checked_at": "..." }
}
```

- The week starts Monday 00:00 in the server's local time zone.
- `median_wait_seconds`: median of `picked_at - created_at` over PRs picked in the last 30 days. `null` if there are none.
- `median_review_seconds`: median of `closed_at - picked_at` over PRs done in the last 30 days. `null` if there are none.
- `sync`: the [GitHub sync status](#get-apisync---sync-status), the same as `GET /api/sync`. It is not filtered by `project`. The dashboard reads it on its usual refresh.
- `update`: what the [update check](#update-check) knows, the same as in `GET /api/health`.

### GitHub sync

prq can keep the queue in step with GitHub: it adds PRs whose review is requested of me, and moves tracked PRs as I review them. My approval moves a PR to `done`; comments and change requests move it to `waiting_on_author`, a change request also within 14 days after my approval. A PR I have not approved moves to `done` (if I reviewed it) or `dropped` (if I did not) when it is merged or closed on GitHub. It only reads from GitHub. Sync is opt-in, off on a fresh database, and can be switched on and off with `PUT /api/config` (`{"sync": true}`) or from the sync icon on the dashboard. Builds without the sync engine report `"code": "disabled"` with the message `GitHub sync is not available in this build`, and refuse `{"sync": true}` with `409`.

#### `GET /api/sync` - sync status

```json
{
  "enabled": true,
  "state": "error",
  "code": "token_invalid",
  "message": "The GitHub token has expired or been revoked.",
  "fix": { "command": "gh auth refresh" },
  "last_run": "2026-12-07T09:30:00Z",
  "next_run": "2026-12-07T09:32:00Z",
  "tracked": 12,
  "added": 0
}
```

| Field | Notes |
|---|---|
| `enabled` | Whether sync is on. |
| `state` | `ok`, `off`, `warn` or `error`: the colour of the dashboard icon (green, grey, amber, red). |
| `code` | Which case this is; see below. |
| `message` | One or two sentences for a person, written by the server. Show it as is. |
| `fix` | What the user can do: `command` to run in a terminal, `url` to open, or both. Left out when there is nothing to do. |
| `last_run` | When the last sync finished. `null` before the first run. |
| `next_run` | When the next sync is due. `null` while sync is off. |
| `tracked` | Open GitHub PRs in the queue. |
| `added` | PRs the last run added. |

| `code` | `state` | Meaning | Usual fix |
|---|---|---|---|
| `ok` | `ok` | Synced. | |
| `disabled` | `off` | Sync is off, or not in this build. | Turn it on. |
| `no_token` | `off` | No GitHub token found. | `gh auth login`, then `POST /api/sync/run`. |
| `gh_missing` | `off` | The GitHub CLI is not installed or not on prq's `PATH`. | `brew install gh` |
| `token_invalid` | `error` | The token expired or was revoked. | `gh auth refresh` |
| `sso_required` | `warn` | An org needs SSO approval for the token. Other orgs still sync. | A link to approve it. |
| `no_access` | `warn` | The token can't read private repos. | `gh auth refresh -s repo` |
| `rate_limited` | `warn` | GitHub's rate limit was hit; sync is paused until the time in `message`. | None; it resumes by itself. |
| `offline` | `warn` | GitHub can't be reached. Sync retries by itself. | `POST /api/sync/run` to retry now. |

When the token comes from `PRQ_GITHUB_TOKEN` rather than `gh`, `token_invalid` and `no_access` have no `fix`: the message says to replace that token. While sync is off, `message` is `Sync with GitHub is off.`

When a user asks why their GitHub PRs are not showing up, read this and pass on `message` and `fix`. `prq sync check` in a terminal runs the same token and access checks.

#### `POST /api/sync/run` - sync now

Re-reads the token, syncs once and returns the new status, as for `GET /api/sync`, with `200`. While sync is off, or paused for GitHub's rate limit, it sends nothing to GitHub and only returns the status. The request waits for the run to finish. Use it after fixing a token problem, so the fix takes effect without a restart. Problems with GitHub show up in the returned status (`code`, `message`, `fix`), not as an HTTP error. In a build without sync it returns the `disabled` status above.

```bash
curl -s -X POST localhost:7777/api/sync/run
```

### Analytics

#### `GET /api/analytics`

How the reviews closed in a window went: throughput, waits, review rounds and who asked. The dashboard page at `/analytics` (press `A` on the queue) shows the same numbers.

- `range`: `7d`, `30d` or `90d`. Default `30d`. Anything else returns `400`.
- `project`: optional project name, matched ignoring case. An unknown project returns zeros.

```bash
curl -s 'localhost:7777/api/analytics?range=30d&project=storefront'
```

```json
{
  "range": "30d", "days": 30, "bucket": "day",
  "from": "2026-11-03T00:00:00Z", "to": "2026-12-02T18:00:00Z",
  "project": "storefront",
  "reviewed": 21, "reviewed_all": 33, "reviewed_prev": 17, "dropped": 2,
  "median_wait_seconds": 115200, "median_wait_prev_seconds": 90000,
  "median_review_seconds": 7200, "median_author_seconds": 0,
  "median_turnaround_seconds": 180000,
  "median_pr": { "id": 31, "title": "Paginate order export", "wait_seconds": 151200,
                 "review_seconds": 5400, "author_seconds": 23400, "turnaround_seconds": 180000 },
  "buckets": [{ "start": "2026-11-03T00:00:00Z", "count": 1 }],
  "by_priority": [{ "priority": 0, "count": 2, "median_wait_seconds": 3600, "median_turnaround_seconds": 20000 }],
  "by_project": [{ "project": "storefront", "count": 12, "median_turnaround_seconds": 150000 }],
  "by_requester": [{ "requester": "lena", "count": 5, "avg_rounds": 1.4 }],
  "projects": [{ "project": "storefront", "reviewed": 12 }, { "project": "platform", "reviewed": 5 }],
  "prs": [{
    "id": 10, "link": "https://github.com/acme/api/pull/470", "repo": "acme/api", "number": 470,
    "title": "Legacy auth cleanup", "project": "storefront", "priority": 2, "requester": "omar", "status": "done",
    "created_at": "2026-11-30T09:00:00Z", "picked_at": "2026-11-30T10:00:00Z", "closed_at": "2026-11-30T10:30:00Z",
    "wait_seconds": 3600, "review_seconds": 1800, "author_seconds": 0, "rounds": 1, "turnaround_seconds": 5400,
    "timeline": [
      { "type": "added", "at": "2026-11-30T09:00:00Z" },
      { "type": "picked", "at": "2026-11-30T10:00:00Z" },
      { "type": "done", "at": "2026-11-30T10:30:00Z" }
    ]
  }]
}
```

Window:

- `to` is now. `from` is local midnight (server time zone) of the oldest day, so `7d` is today and the 6 days before. The previous period is the same number of days just before `from`.
- A PR is in the window when it is `done` or `dropped` and its `closed_at` is in it. `reviewed` counts `done` PRs, `dropped` counts `dropped` ones, and `reviewed_prev` counts `done` PRs in the previous period.
- `buckets` count `done` PRs, oldest first: one per day for `7d` and `30d` (`bucket: "day"`), or 7-day spans counted back from today for `90d` (`bucket: "week"`; the oldest is shorter and starts at `from`).

Per PR, from the event log. Only the PR's latest lifecycle counts: it starts at its last `reopened` event, or at `created_at` if it was never reopened.

- `wait_seconds`: total time in `queued`: from the start to the first `picked`, plus any time back in the queue after a `requeued`. `null` if it was never picked (dropped from the queue). `picked_at` is the first pick.
- `review_seconds`: total time in `reviewing` (from `picked` or `resumed` to `commented`, `requeued`, `done` or `dropped`).
- `author_seconds`: total time in `waiting_on_author` (from `commented` to `resumed`, `requeued`, `done` or `dropped`).
- `rounds`: number of review stretches (`picked` or `resumed`), not counting one that ended in `requeued`. 0 if never picked.
- `turnaround_seconds`: the closing `done` or `dropped` event minus the start (`closed_at` if there is no such event). For a `done` PR it equals wait + review + author time.
- `timeline`: the lifecycle's state events in order, starting with `added` or `reopened`.

Totals:

- `reviewed_all`: `done` PRs in the window ignoring the `project` filter, including PRs with no project. The page's "All" tab shows it.
- `median_pr`: the window's `done` PR with the median turnaround (the lower of the two middle ones when the count is even), with its phases. They add up to its `turnaround_seconds`, which the separate medians do not. `null` when there are no `done` PRs.
- All medians are over the window's `done` PRs and are `null` when there are none. `median_author_seconds` includes PRs with no author time (0). `median_wait_prev_seconds` is over the previous period's `done` PRs.
- `by_priority`: always P0 to P3. `by_project`: PRs without a project are grouped under `""`. `by_project` and `by_requester` are sorted by count, then name. `avg_rounds` is rounded to 2 decimals.
- `projects`: `done` count per project in the window, ignoring the `project` filter, most first. For the page's tabs; PRs without a project are left out.
- `prs`: the window's `done` and `dropped` PRs, newest `closed_at` first. `project` is `null` when the PR has none.

### Read-only SQL

#### `POST /api/query`

Runs one SQL statement on a read-only connection and returns at most 5000 rows. Writes fail with 400.

```bash
curl -s -X POST localhost:7777/api/query -H 'Content-Type: application/json' \
  -d '{"sql": "SELECT status, count(*) AS n FROM prs GROUP BY status"}'
```

```json
{ "columns": ["status", "n"], "rows": [["queued", 4], ["done", 31]] }
```

You can also open the database with the `sqlite3` CLI:

```bash
sqlite3 -readonly ~/.prq/prq.db
```

Write through the HTTP API, not the file, so every change lands in the audit log.

### Other

- `GET /api/health` returns `{"ok": true, "version": "v0.1.0", "update": {...}}`. `version` is the release tag the binary was built from, a Go pseudo-version between releases, or `dev` for builds without git information (see "Versions and releases" in the README). `update` is described under [Update check](#update-check).
- `GET /api/config` returns `{"name": "...", "sync": true, "update_check": true}`. `name` is the dashboard greeting name, empty when none is set; a name saved with `PUT` wins, otherwise it is `-name`, then `PRQ_NAME`. `sync` is whether [GitHub sync](#github-sync) is on. `update_check` is whether the [update check](#update-check) is switched on: `false` after `{"update_check": false}`, and always `false` when `-update-check=false` or `PRQ_UPDATE_CHECK=off`.
- `PUT /api/config` saves the fields it is sent, any of `name`, `sync` and `update_check`, and returns the new config. Other fields are ignored. A body with none of them, a body that is not a JSON object, `name` that is not a string, or `sync` or `update_check` that is not `true` or `false` is `400`. Every field is checked before anything is saved, so a bad field saves nothing; if saving one field fails after others were applied, they are put back.
  - `{"name": "Ada"}` saves the greeting name. Surrounding space is trimmed. `{"name": ""}` clears the saved name, so `-name` / `PRQ_NAME` applies again (the response shows it). At most 80 characters, no control characters; otherwise `400`. The dashboard does this when you double-click the greeting.
  - `{"sync": true}` or `{"sync": false}` turns GitHub sync on or off at once, without a restart, and the choice survives restarts. Turning it on runs a sync right away. In a build without sync, `{"sync": true}` is `409`.
  - `{"update_check": false}` stops the update check, and the choice survives restarts; `{"update_check": true}` turns it back on, and checks right away if a check is due. When `-update-check=false` or `PRQ_UPDATE_CHECK=off`, `true` is `409`.
- `GET /api/docs` returns this file as `text/markdown`.
- `GET /analytics` serves the analytics page; `GET /` serves the queue.

### Update check

About a minute after start, then once a day, prq asks `https://api.github.com/repos/thakreyn/prq/releases/latest` for the latest release, without a token. The answer is saved in `settings` (`update_latest`), so a restart does not ask again. After a failure it tries again six hours later. Builds that report `dev` never check. prq only reports a release; it never downloads or installs one.

The `update` block in `GET /api/health` and `GET /api/summary`:

```json
{ "enabled": true, "current": "v0.3.0", "latest": "v0.4.0", "url": "https://github.com/thakreyn/prq/releases/tag/v0.4.0", "available": true, "checked_at": "2026-12-17T09:00:00Z" }
```

- `enabled`: whether prq checks: not switched off, not turned off by flag or environment, and not a `dev` build.
- `current`: the running version.
- `latest`, `url`, `checked_at`: the last answer, its release page and when it came. Left out before the first answer. A saved answer stays when checks are switched off.
- `available`: `latest` is newer than `current`, by semantic versioning. A build between releases (a pseudo-version such as `v0.3.1-0.2026...`) counts as newer than the release before it and older than the next one.

## Schema

```sql
CREATE TABLE projects (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE COLLATE NOCASE,
  type       TEXT NOT NULL DEFAULT 'client'
             CHECK (type IN ('internal','client','personal','experimental')),
  created_at TEXT NOT NULL
);

CREATE TABLE tags (
  id          INTEGER PRIMARY KEY,
  name        TEXT NOT NULL UNIQUE COLLATE NOCASE,
  description TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL
);

CREATE TABLE prs (
  id         INTEGER PRIMARY KEY,
  link       TEXT NOT NULL UNIQUE,
  repo       TEXT NOT NULL DEFAULT '',
  number     INTEGER,
  title      TEXT NOT NULL DEFAULT '',
  requester  TEXT NOT NULL DEFAULT '',
  project_id INTEGER REFERENCES projects(id) ON DELETE SET NULL,
  priority   INTEGER NOT NULL DEFAULT 2 CHECK (priority BETWEEN 0 AND 3),
  status     TEXT NOT NULL DEFAULT 'queued'
             CHECK (status IN ('queued','reviewing','waiting_on_author','done','dropped')),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  picked_at  TEXT,
  closed_at  TEXT,
  remote_id       TEXT,  -- GitHub sync (schema v1); NULL for PRs not synced
  last_review_sha TEXT,
  synced_at       TEXT   -- a GitHub time, see the PR fields above
);
CREATE UNIQUE INDEX prs_remote_id ON prs(remote_id);

CREATE TABLE sync_runs (    -- one row per sync, the newest 500 kept; never holds the token
  id             INTEGER PRIMARY KEY,
  started_at     TEXT NOT NULL,
  finished_at    TEXT NOT NULL,
  code           TEXT NOT NULL,             -- a GET /api/sync code, e.g. ok, offline
  error          TEXT NOT NULL DEFAULT '',
  added          INTEGER NOT NULL DEFAULT 0,
  rate_remaining INTEGER
);

CREATE TABLE settings (     -- key/value; "name" is the greeting name, "github_sync" is on/off, "update_check" is "off" when switched off, "update_latest" is the last update answer
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE pr_tags (
  pr_id  INTEGER NOT NULL REFERENCES prs(id) ON DELETE CASCADE,
  tag_id INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
  PRIMARY KEY (pr_id, tag_id)
);

CREATE TABLE events (
  id          INTEGER PRIMARY KEY,
  pr_id       INTEGER NOT NULL REFERENCES prs(id) ON DELETE CASCADE,
  type        TEXT NOT NULL,
  from_status TEXT,
  to_status   TEXT,
  data        TEXT NOT NULL DEFAULT '{}',  -- JSON
  note        TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL
);
```

The database is at schema version 1 (`PRAGMA user_version`). Version 1 added the three sync columns, `prs_remote_id` and `sync_runs`; an older prq ignores them.

Timestamps are stored as RFC 3339 UTC text, so SQLite's `unixepoch()` and `julianday()` work on them directly.

## Sample queries

Time each PR waited before I picked it, in hours:

```sql
SELECT id, title, round((unixepoch(picked_at) - unixepoch(created_at)) / 3600.0, 1) AS wait_h
FROM prs WHERE picked_at IS NOT NULL ORDER BY wait_h DESC;
```

Review rounds per PR (one round per `commented` event, plus the final pass):

```sql
SELECT p.id, p.title, count(e.id) + 1 AS rounds
FROM prs p LEFT JOIN events e ON e.pr_id = p.id AND e.type = 'commented'
WHERE p.status = 'done' GROUP BY p.id ORDER BY rounds DESC;
```

PRs done per week:

```sql
SELECT strftime('%Y-W%W', closed_at) AS week, count(*) AS done
FROM prs WHERE status = 'done' GROUP BY week ORDER BY week;
```

Time spent waiting on authors, per PR (each `commented` paired with the next `resumed` or close):

```sql
SELECT c.pr_id,
       sum(unixepoch(coalesce(
         (SELECT min(n.created_at) FROM events n
          WHERE n.pr_id = c.pr_id AND n.created_at > c.created_at
            AND n.type IN ('resumed','done','dropped')),
         strftime('%Y-%m-%dT%H:%M:%SZ','now'))) - unixepoch(c.created_at)) / 3600.0 AS waiting_h
FROM events c WHERE c.type = 'commented' GROUP BY c.pr_id;
```

Open load by project:

```sql
SELECT coalesce(pj.name, '(none)') AS project, p.status, count(*) AS n
FROM prs p LEFT JOIN projects pj ON pj.id = p.project_id
WHERE p.status IN ('queued','reviewing','waiting_on_author')
GROUP BY project, p.status;
```
