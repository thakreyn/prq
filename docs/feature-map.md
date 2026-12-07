# Feature map

One row per feature. Agents use it as a checklist in the `verify` skill, against a sandbox (`scripts/sandbox.sh up --seed`), never port 7777. Add a row when you add a feature.

| Feature | How to check | Expected result | Test |
|---|---|---|---|
| Add a PR | `POST /api/prs` with a GitHub, GitLab or Bitbucket link | `201`, with `repo` and `number` read from the link | `TestCreateParsesLinks` |
| Duplicate link | Add the same link twice | `409`, with the existing PR | `TestCreateValidationAndDuplicate`, smoke |
| Projects and tags | Add PRs with project `Storefront` and `storefront` | One project; names ignore case | `TestCreateProjectsAndTagsCaseInsensitive` |
| Moves | `POST /api/prs/{id}/{action}` for each arrow in the README diagram | Allowed moves return the PR, others `409` | `TestStateMachineAllowedMoves`, `TestStateMachineForbiddenMoves` |
| Queue order and pick next | `POST /api/prs/pick-next`, with and without `?project=` | Takes the highest priority, then oldest. `404` when empty | `TestQueueOrderAndPickNext`, smoke |
| Edit and delete | `PATCH` and `DELETE /api/prs/{id}` | Only sent fields change. Delete returns `204` and removes the events | `TestPatch`, `TestDelete` |
| Audit log | `GET /api/events` after a write | One event per write, with its note | `TestStateMachineAllowedMoves` |
| Summary | `GET /api/summary` | Lane counts, done this week, median wait and review time | `TestSummary`, `TestWeekStartIsMondayLocal` |
| Analytics | `GET /api/analytics?range=7d` (also `30d`, `90d`, `&project=storefront`), and open `/analytics` or press `A` on the queue; use `scripts/sandbox.sh up --seed --history` for 90 days of data | Reviewed and dropped counts, medians and buckets for the window; `400` for any other range; the page shows the same numbers in both themes | `TestAnalyticsLifecycleNumbers`, `TestAnalyticsReopenedUsesLastLifecycle`, `TestAnalyticsDroppedFromQueue`, `TestAnalyticsMedians`, `TestAnalyticsRangeWindow`, `TestAnalyticsProjectFilter`, `TestAnalyticsBuckets`, `TestAnalyticsBadRangeAndPage`, `see-ui` |
| Read-only SQL | `POST /api/query` with a `SELECT`, then a `DELETE` | Rows for the `SELECT`. `400` for the `DELETE`, and nothing removed | `TestQueryIsReadOnly`, `TestQueryRowCap`, smoke |
| Dashboard | `make shots` | All four lanes and the header stats match `GET /api/summary`, in both themes | smoke (page loads), `see-ui` |
| Greeting name | Start with `-name Ada` or `PRQ_NAME=Ada`, then without either; `GET /api/config` and open `/`. Then `PUT /api/config` with `{"name":"Grace"}`, and with `{"name":""}`; or double-click the greeting, type, press Enter | `{"name":"Ada"}` and "Good morning, Ada."; without a name, `{"name":""}` and "Good morning."; a saved name wins over `-name`, and clearing it restores the default | `TestConfigName`, `TestConfigWithoutName`, `TestGreetingName`, `TestPlistScript` |
| Dashboard actions | Click Pick next (or press `P`), card buttons, the priority label and `...` | Cards move lanes or priority; the page refreshes within 10 s | manual (`claude-in-chrome`) |
| Version | `prq -version` and `GET /api/health` on a build from a tag, from between tags, and from `go run` | The tag (`v0.1.0`), a pseudo-version, and `dev`; health shows the same value | `TestMiscEndpoints`, manual |
| Release binaries | `make release` on a clean checkout of a tag, on an untagged commit, with uncommitted changes, and at a tag that is not a version (`release-1`) | Four binaries in `dist/` that each report the tag; the others stop with a message | manual |
