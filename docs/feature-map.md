# Feature map

One row per feature. Agents use it as a checklist in the `verify` skill, against a sandbox (`scripts/sandbox.sh up --seed`), never port 7777. Add a row when you add a feature.

For GitHub sync, start a fake GitHub and a sandbox synced with it; never point a sandbox at the real GitHub:

```bash
go build -o /tmp/fakegithub ./internal/fakegithub/cmd/fakegithub
/tmp/fakegithub -token prq-sandbox-fake-token &      # prints url=http://127.0.0.1:PORT
PRQ_SANDBOX=local scripts/sandbox.sh up --seed --github http://127.0.0.1:PORT
curl -s -X POST http://127.0.0.1:PORT/_fake/request -d '{"repo":"acme/shop","number":900,"title":"Synced"}'
curl -s -X POST http://127.0.0.1:PORT/_fake/fail -d '{"mode":"unauthorized"}'   # or sso, no_access, rate_limited, offline, ""
```

Browser tests are `scripts/browser.sh` (run by `make verify`).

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
| Sync on and off | `GET /api/config`, then `PUT /api/config` with `{"sync":true}` and `{"sync":false}`; restart with and without `-sync` / `PRQ_SYNC=on` | Off on a fresh database; on syncs at once; off sends nothing more to GitHub, even on `POST /api/sync/run`; the saved choice wins over `-sync` after a restart | `TestSyncScenario`, `TestPutConfigShapes`, `TestPutConfigAllOrNothing`, `TestDefaultOnAndSavedSetting`, `TestLoopTogglesWithoutRestart`, `TestSyncDefault`, browser "keyboard: … Space toggles" |
| Sync adds and closes PRs | With sync on, request a review on the fake, `POST /api/sync/run`; pick it; review and merge it on the fake; run. Close another without a review; run | The PR is added (`remote_id` set, `added` event with `"source":"github"`), then `done`; the other `dropped`; a hand-added `/files` link is matched, not duplicated; a manual move is not undone | `TestSyncScenario`, `TestAddsRequestedPR`, `TestFilesLinkIsNotDuplicated`, `TestStaleFetchDoesNotUndoManualMove`, `TestDecisionTable`, `TestScenarioRequestToDone` |
| Status icon and popover | Open `/` in each state; hover the icon, Tab to it, Tab to the switch and press Space, press Escape | Dot green for `ok`, amber for `warn`, red for `error`, none for `off`; the popover opens on hover and focus, stays open moving into it, keeps focus and stays open while toggling, and Escape closes it and returns focus | `scripts/browser.sh`, `see-ui` |
| `GET /api/sync` and `summary.sync` | `GET /api/sync` and `GET /api/summary` | The same status: `enabled`, `state`, `code`, `message`, `fix`, `last_run`, `next_run`, `tracked`, `added` | `TestSyncStatusAndRun`, `TestSyncResponseShapes`, `TestSyncScenario` |
| `POST /api/sync/run` | After a fake failure, set the fake back to `""` and run | Re-reads the token, syncs and returns the new status; nothing is sent while off or rate-limited | `TestSyncStatusAndRun`, `TestRunSyncWhileOff`, `TestTokenReReadOn401`, `TestTogglingDoesNotBypassRateLimit`, `TestRateLimitedWaitsForReset` |
| Status codes and fixes | `_fake/fail` with each mode, run; a sandbox with `-github-token-cmd true` (no token) and `/nonexistent/gh` (gh missing) | `token_invalid` red with `gh auth refresh`; `sso_required` amber with the SSO link; `no_access` amber with `gh auth refresh -s repo`; `rate_limited` amber, paused; `offline` amber; `no_token` with `gh auth login`; `gh_missing` with `brew install gh`; `disabled` while off. The token is never in a status, log or `sync_runs` | `TestStateAndFixForEachCode`, `TestClassifyHTTP`, `TestClassifyGraphQL`, `TestPartialSSOKeepsOtherOrgsSyncing`, `TestNoTokenEndToEnd`, `TestTokenCommand`, `TestTokenNeverLeaks` |
| `prq sync check` | `PRQ_GITHUB_URL=<fake> prq sync check -db <sandbox db> -github-token-cmd "echo prq-sandbox-fake-token"`, with the fake OK and failing | Prints the status, message and fix; exit `0` when ok, `1` otherwise, `2` for bad arguments; never creates the database | `TestCheck`, `TestPrintCheck`, `TestParseFlags` |
| Migration and backup | Start the new binary on a database made by v0.1.0 | `prq.db.bak-v1` written first, PRs and events intact, `user_version` 1, sync columns and `sync_runs` present; a second start does not back up again; a failed backup stops prq and changes nothing | `TestMigrationAndRollback`, `TestMigrateExistingDatabase`, `TestMigrateConcurrentOpen`, `TestMigrateBackupFailure`, `TestMigrateTwiceIsNoop` |
| Rollback to v0.1.0 | Run v0.1.0 on the migrated database | It lists, adds, moves and deletes PRs, including ones added by sync | `TestMigrationAndRollback`, `TestOlderBinaryOnMigratedDatabase` |
| launchd plist: gh path, no token | `scripts/plist.sh out.plist` with `gh` on `PATH`, in a folder with a space, and without `gh`; with `PRQ_GITHUB_TOKEN` set | `-github-token-cmd "<abs path to gh> auth token"` (quoted when the path has a space); left out, with a note, without `gh`; the token never appears in the file | `TestPlistScript` ("gh found", "gh missing", "gh path with a quote is not recorded"), `TestSplitCommand` |
