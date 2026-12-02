-- Moves the sample data from scripts/seed.sh back in time, so the dashboard
-- shows ages like "2d" and "7h" instead of "<1m". Run only against a sandbox
-- database (scripts/sandbox.sh up --seed does this). Done PRs move back by
-- minutes, not hours, so they stay in "Completed this week".
UPDATE prs SET
  created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at, printf('-%d hours', 26 + (id * 13) % 60)),
  updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', updated_at, printf('-%d hours', 2 + (id * 5) % 20)),
  picked_at  = CASE WHEN picked_at IS NULL THEN NULL
               ELSE strftime('%Y-%m-%dT%H:%M:%SZ', picked_at, printf('-%d hours', 2 + (id * 5) % 20)) END,
  closed_at  = CASE WHEN closed_at IS NULL THEN NULL
               ELSE strftime('%Y-%m-%dT%H:%M:%SZ', closed_at, printf('-%d minutes', 10 + (id * 7) % 50)) END;

UPDATE events SET
  created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at, printf('-%d hours', 2 + (coalesce(pr_id, 0) * 5) % 20));
