---
name: verify
description: Run all prq checks and report the result. Use before each commit, and when the user asks to verify, test or check prq.
---

# Verify

1. Run `make verify`. It runs gofmt, go vet, go test, build and a smoke test against a Docker sandbox, in that order, and stops at the first failure. If it says Docker is not running, stop and ask the human to start Docker Desktop.
2. If a check fails, read only the failed output. Repair the cause. Run `make verify` again.
3. If the change affects the dashboard (`web/static/`, or an API field the dashboard shows), use the `see-ui` skill too.
4. Open `docs/feature-map.md`. For each feature that the change touches, do its check against a sandbox (see below).
5. If you added a test, prove it: remove the code that the test guards, run the test, see it fail, then put the code back. Report the failure that you saw.
6. Report one line for each check: name, pass or fail, time.
7. Add a trailer to the commit message:
   `Verified: make verify (pass), see-ui (pass|skipped)`
   If you ran no checks, write `Verified: none`.

## Sandbox

A sandbox is a prq server in a Docker container, built from the working tree. Its database lives in memory inside the container, so removing the container deletes all its data. It listens on a random port on 127.0.0.1.

```bash
scripts/sandbox.sh up --seed        # prints name=... and url=...; --seed adds 11 sample PRs
curl -s "$url/api/summary"          # call the API
scripts/sandbox.sh sql "$name" 'SELECT id, status FROM prs'
scripts/sandbox.sh down "$name"     # always, when you are done
```

- Rebuild after each code change: `down`, then `up` again. A running sandbox keeps the code it started with.
- Use `down` with your sandbox's name. `down` with no name removes every sandbox, including ones other agents are using.
- `scripts/sandbox.sh list` shows sandboxes that are still running.

## Rules

- Never run checks against the real server on port 7777 or the database in `~/.prq`. That is the human's live queue. Use a sandbox, or `make run` (port 7778, `./dev.db`).
- Do not add retries or sleeps to a flaky test. Find the cause. If you cannot find it, stop and ask the human.
- Do not change or remove a test to make a check pass. Ask the human first.
- If a check fails three times, stop. Tell the human what you tried.
