# Feature map

Each row is one feature, from the view of the person or agent using prq. Agents use it as a checklist in the `verify` skill. Run each check against a sandbox (`scripts/sandbox.sh up --seed`), never against port 7777. Add a row when you add a feature.

## API

| Feature | How to check | Expected result | Test |
|---|---|---|---|
| Health | `GET /api/health` | `{"ok":true}` | `scripts/smoke.sh` |
| Add a PR | `POST /api/prs` with a GitHub, GitLab or Bitbucket link | `201`. `repo` and `number` come from the link | `TestCreateParsesLinks` |
| Duplicate link | Add the same link twice | `409`, with the existing PR in the body | `TestCreateValidationAndDuplicate`, `scripts/smoke.sh` |
| Projects and tags | Add PRs with `project: "Costwise"` and `"costwise"` | One project. Names match without regard to case | `TestCreateProjectsAndTagsCaseInsensitive` |
| Moves | `POST /api/prs/{id}/{action}` for each arrow in the README diagram | Allowed moves return the PR. Others return `409` | `TestStateMachineAllowedMoves`, `TestStateMachineForbiddenMoves` |
| Queue order | `GET /api/prs?status=queued` | Priority first (0 to 3), then oldest first | `TestQueueOrderAndPickNext` |
| Pick next | `POST /api/prs/pick-next`, with and without `?project=` | Picks the head of the queue. `404` when it is empty | `TestQueueOrderAndPickNext`, `scripts/smoke.sh` |
| Edit | `PATCH /api/prs/{id}` with `priority` or `tags` | Only the sent fields change. `tags` replaces the list | `TestPatch` |
| Delete | `DELETE /api/prs/{id}` | `204`. The PR and its events are gone | `TestDelete` |
| Audit log | `GET /api/events` after any write | One event per write, with the note if one was sent | `TestStateMachineAllowedMoves` |
| Summary | `GET /api/summary` | Counts per lane, done this week, median wait and review time | `TestSummary`, `TestWeekStartIsMondayLocal` |
| Read-only SQL | `POST /api/query` with a `SELECT`, then a `DELETE` | The `SELECT` returns `columns` and `rows`. The `DELETE` returns `400` and removes nothing | `TestQueryIsReadOnly`, `TestQueryRowCap`, `scripts/smoke.sh` |
| API docs | `GET /api/docs` | `docs/API.md` as `text/markdown` | `TestMiscEndpoints`, `scripts/smoke.sh` |

## Dashboard

| Feature | How to check | Expected result | Test |
|---|---|---|---|
| Lanes | `make shots` | Up next, Reviewing, Waiting on author and Completed this week each show their cards | `scripts/smoke.sh` (files load), `see-ui` |
| Header stats | `make shots` | Queued, in progress, done this week and median wait match `GET /api/summary` | `see-ui` |
| Project filter | `scripts/shots.sh --page '#project=costwise'` | Only costwise cards. The choice stays after a reload | `see-ui` |
| Pick next | Click Pick next, or press `P` | The head of the queue moves to Reviewing | manual (`claude-in-chrome`) |
| Card actions | Click Pick, Commented, Resume or Done on a card | The card moves to the next lane | manual (`claude-in-chrome`) |
| Priority menu | Click the `P1` label on a card | A menu with P0 to P3. Picking one moves the card in the queue | manual (`claude-in-chrome`) |
| More menu | Click `...` on a card | Drop for open PRs, Reopen for done or dropped ones | manual (`claude-in-chrome`) |
| Live refresh | Add a PR through the API while the page is open | The card shows up within 10 seconds, without a reload | manual (`claude-in-chrome`) |
| Themes | `make shots` | Light and dark both readable | `see-ui` |
| Phone width | `make shots` | No sideways scroll at 390 px. Cards stack | `see-ui` |
