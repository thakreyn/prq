---
name: verify
description: Run all prq checks and report the result. Use before each commit, and when the user asks to verify, test or check prq.
---

# Verify

1. Run `make verify`. It runs gofmt, go vet, go test, build and a smoke test against a sandbox, and stops at the first failure. On the human's own machine the sandbox is a Docker container; if Docker is not running, ask the human to start it. In a cloud session (`CLAUDE_CODE_REMOTE=true`) it is a local process and Docker is not needed.
2. If a check fails, read only the failed output, repair the cause, and run `make verify` again.
3. If the change affects the dashboard, use the `see-ui` skill too.
4. Open `docs/feature-map.md`. For each feature the change touches, do its check against a sandbox.
5. If you added a test, prove it: remove the code it guards, see the test fail, then put the code back. Report the failure you saw.
6. Report one line per check: name, pass or fail.
7. Add a trailer to the commit message: `Verified: make verify (pass), see-ui (pass|skipped)`, or `Verified: none`.

## Sandbox

A prq server built from the working tree, on a random port. In Docker mode its database lives in memory; in local mode (cloud sessions) it lives in a temp dir. Either way `down` deletes it. `scripts/sandbox.sh mode` prints which mode is active.

```bash
scripts/sandbox.sh up --seed        # prints name=... and url=...; --seed adds sample PRs
scripts/sandbox.sh up --seed --history  # also ~90 days of closed reviews, for analytics
scripts/sandbox.sh sql "$name" 'SELECT id, status FROM prs'
scripts/sandbox.sh down "$name"     # always, when done
```

A sandbox keeps the code it started with. After a change, `down` and `up` again. Pass your sandbox's name to `down`; without one it removes every sandbox, including other agents'.

## Rules

- Never test against port 7777 or `~/.prq`. That is the human's live queue.
- Do not add retries or sleeps to a flaky test. Find the cause, or stop and ask.
- Do not change or remove a test to make a check pass. Ask the human first.
- If a check fails three times, stop and tell the human what you tried.
