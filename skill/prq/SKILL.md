---
name: prq
description: Manage the user's local PR review queue (prq). Use when the user asks to add a PR to the queue, move a PR (picked, commented, done, dropped), change priority, see what is pending, or analyse review stats.
---

# prq: the PR review queue

prq runs locally at `http://127.0.0.1:7777`. No auth. Full reference: `curl -s localhost:7777/api/docs`. Read it when a call below does not cover the request.

First check it is up: `curl -s localhost:7777/api/health`. If that fails, tell the user to run `make install` in the prq repo. Do not start a server yourself.

## GitHub sync

prq may sync with GitHub (the user turns it on from the dashboard; it is off by default). When it is on, PRs whose review is requested of the user are added by sync, move to `done` when the user approves on GitHub, to `waiting_on_author` when the user comments or requests changes (a change request also brings back a PR approved in the last 14 days), back to `reviewing` when the review is requested again, from `done` or `dropped` to `queued` when it is requested again, and leave the queue by themselves when merged or closed on GitHub. Sync's moves carry `"source": "github"` and a `github_event` in their event data. Check with `GET /api/sync` (`enabled`, `code`, `message`, `fix`).

- Before adding a GitHub PR yourself, check whether it is already tracked: `GET /api/prs` and match repo and number. If sync is on and the user's review is requested, sync adds it within a couple of minutes; don't add it as well. Adding it anyway is harmless (sync matches it by repo and number), but say so instead of reporting a duplicate.
- Events and PRs from sync carry `"source": "github"` in the event `data` and a `remote_id` on the PR. When reporting history, say which moves came from GitHub.
- If the user asks why PRs are missing, or `GET /api/sync` shows a `code` other than `ok` or `disabled`, pass on `message` and `fix` as is: e.g. "Sync can't read your token: run `gh auth refresh`, then press Retry on the sync icon." After they fix it, `POST /api/sync/run` syncs at once. `prq sync check` in a terminal runs the same checks.
- Never ask the user for a token, put one in a command, or set `PRQ_GITHUB_TOKEN` for them. Never turn sync on or off unless asked (`PUT /api/config` with `{"sync": true}`).

## Add a PR

Fill in every field you can find from the user's message or the PR page. Only `link` is required.

```bash
curl -s -X POST localhost:7777/api/prs -H 'Content-Type: application/json' -d '{
  "link": "https://github.com/acme/api/pull/481",
  "title": "Add rate limiter to ingest",
  "requester": "priya",
  "project": "storefront",
  "tags": ["backend"],
  "priority": 2
}'
```

- `priority`: 0 urgent, 1 high, 2 normal (default), 3 low. Map the user's words to these.
- `project` and `tags` are names. New ones are created on first use, so reuse existing names: check `GET /api/projects` and `GET /api/tags` first.
- `409` means the link is already queued. Report the existing PR from the response instead of retrying.

## Find a PR

`GET /api/prs?status=queued,reviewing,waiting_on_author` lists open PRs. Match the user's description (repo, number, title) to get its `id`. Ask if more than one matches.

## Move a PR

`POST /api/prs/{id}/{action}` with optional body `{"note": "..."}`:

| User says | action |
|---|---|
| started / picked it up | `pick` |
| left comments, waiting on author | `comment` |
| author pushed, back to it | `resume` |
| approved / merged / finished | `done` |
| not reviewing it after all | `drop` |
| put it back in the queue, picked it by mistake | `requeue` |
| undo a done or drop | `reopen` |

`POST /api/prs/pick-next` picks the head of the queue. A `409` means the move is not allowed from the current status; tell the user the current status.

## Edit a PR

`PATCH /api/prs/{id}` with only the changed fields, e.g. `{"priority": 0}` or `{"tags": ["backend","hotfix"]}` (replaces the list).

## Analyse

For review stats over the last 7, 30 or 90 days (count reviewed, median wait, review and turnaround times, rounds, per project and requester), use `GET /api/analytics?range=30d` (optional `&project=name`). The user can see the same at `http://127.0.0.1:7777/analytics`.

For anything else, run read-only SQL: `POST /api/query` with `{"sql": "SELECT ..."}`, or `sqlite3 -readonly ~/.prq/prq.db`. The schema and sample queries are in `/api/docs`. Never write to the database file; writes go through the API so the audit log stays complete.

## Reporting back

After a write, confirm in one line: what changed, the PR title, and its new status or priority.
