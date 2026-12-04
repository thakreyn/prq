---
name: prq
description: Manage the user's local PR review queue (prq). Use when the user asks to add a PR to the queue, move a PR (picked, commented, done, dropped), change priority, see what is pending, or analyse review stats.
---

# prq: the PR review queue

prq runs locally at `http://127.0.0.1:7777`. No auth. Full reference: `curl -s localhost:7777/api/docs`. Read it when a call below does not cover the request.

First check it is up: `curl -s localhost:7777/api/health`. If that fails, tell the user to run `make install` in the prq repo. Do not start a server yourself.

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
| undo a done or drop | `reopen` |

`POST /api/prs/pick-next` picks the head of the queue. A `409` means the move is not allowed from the current status; tell the user the current status.

## Edit a PR

`PATCH /api/prs/{id}` with only the changed fields, e.g. `{"priority": 0}` or `{"tags": ["backend","hotfix"]}` (replaces the list).

## Analyse

For review stats over the last 7, 30 or 90 days (count reviewed, median wait, review and turnaround times, rounds, per project and requester), use `GET /api/analytics?range=30d` (optional `&project=name`). The user can see the same at `http://127.0.0.1:7777/analytics`.

For anything else, run read-only SQL: `POST /api/query` with `{"sql": "SELECT ..."}`, or `sqlite3 -readonly ~/.prq/prq.db`. The schema and sample queries are in `/api/docs`. Never write to the database file; writes go through the API so the audit log stays complete.

## Reporting back

After a write, confirm in one line: what changed, the PR title, and its new status or priority.
