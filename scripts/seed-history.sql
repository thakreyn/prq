-- Adds about 90 days of closed reviews to a database seeded by scripts/seed.sh,
-- so the analytics page has history to show. Run only against a sandbox
-- database: scripts/sandbox.sh up --seed --history does this.
--
-- Every PR here closed before Monday 00:00 (local time) of the current week,
-- so the dashboard's "done this week" count is unchanged. Values are
-- pseudo-random but deterministic, from arithmetic on the row number, and
-- relative to now. Waits grow with priority (P0 minutes, P3 days); each PR
-- has 1 to 3 review rounds with matching events.

CREATE TEMP TABLE h AS
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 72),
week AS (
  SELECT strftime('%Y-%m-%dT%H:%M:%SZ', date('now', 'localtime', '-6 days', 'weekday 1'), 'utc') AS ws
),
base AS (
  SELECT i,
    CASE WHEN i % 10 < 6 THEN 'storefront' WHEN i % 10 < 9 THEN 'platform' ELSE 'side' END AS project,
    CASE WHEN (i * 7) % 10 = 0 THEN 0 WHEN (i * 7) % 10 < 4 THEN 1 WHEN (i * 7) % 10 < 8 THEN 2 ELSE 3 END AS priority,
    CASE WHEN (i * 13) % 10 < 4 THEN 1 WHEN (i * 13) % 10 < 8 THEN 2 ELSE 3 END AS rounds0,
    -- About one in twelve is dropped; half of those never left the queue.
    CASE WHEN i % 12 = 5 THEN CASE WHEN i % 24 = 5 THEN 'queue' ELSE 'review' END END AS drop_kind,
    1200 + (i * 331) % 5400 AS review,  -- 20m to 1h50m per round
    3600 + (i * 2017) % 86400 AS author, -- 1h to 25h per round trip
    -- Closed i * ~29h before the week started, so the oldest is ~87 days back.
    strftime('%Y-%m-%dT%H:%M:%SZ', (SELECT ws FROM week),
      printf('-%d seconds', (i * 29 + (i * 37) % 17) * 3600 + (i * 911) % 3600 + 600)) AS closed
  FROM n
),
shaped AS (
  SELECT *,
    CASE priority
      WHEN 0 THEN 900 + (i * 977) % 5400           -- 15m to 1h45m
      WHEN 1 THEN 7200 + (i * 7919) % 28800        -- 2h to 10h
      WHEN 2 THEN 28800 + (i * 104729) % 115200    -- 8h to 40h
      ELSE 108000 + (i * 15485863) % 324000        -- 30h to 120h
    END AS wait,
    CASE drop_kind WHEN 'queue' THEN 0 WHEN 'review' THEN 1 ELSE rounds0 END AS rounds
  FROM base
)
SELECT i, project, priority, rounds, review, author, wait, closed,
  CASE WHEN drop_kind IS NULL THEN 'done' ELSE 'dropped' END AS status,
  strftime('%Y-%m-%dT%H:%M:%SZ', closed,
    printf('-%d seconds', wait + rounds * review + max(rounds - 1, 0) * author)) AS created,
  CASE project
    WHEN 'storefront' THEN CASE (i * 7) % 5 WHEN 0 THEN 'priya' WHEN 1 THEN 'marco' WHEN 2 THEN 'lena' WHEN 3 THEN 'omar' ELSE 'ana' END
    WHEN 'platform' THEN CASE (i * 5) % 3 WHEN 0 THEN 'dev' WHEN 1 THEN 'sam' ELSE 'renovate' END
    ELSE 'me'
  END AS requester,
  CASE project
    WHEN 'storefront' THEN CASE WHEN i % 2 = 0 THEN 'acme/api' ELSE 'acme/web' END
    WHEN 'platform' THEN 'acme/infra'
    ELSE 'me/prq'
  END AS repo,
  CASE project
    WHEN 'storefront' THEN CASE WHEN i % 2 = 0 THEN 200 + i ELSE 1000 + i END
    WHEN 'platform' THEN 100 + i
    ELSE 10 + i
  END AS number,
  CASE project
    WHEN 'storefront' THEN CASE (i * 3) % 10
      WHEN 0 THEN 'Fix rounding in cart totals' WHEN 1 THEN 'Cache shipping rates per day'
      WHEN 2 THEN 'Stock alerts: email digest' WHEN 3 THEN 'Search: filter by category'
      WHEN 4 THEN 'Speed up catalog import' WHEN 5 THEN 'Retry failed webhook deliveries'
      WHEN 6 THEN 'Chart tooltips show currency' WHEN 7 THEN 'Remove unused feature flags'
      WHEN 8 THEN 'Paginate audit log API' ELSE 'Validate tag keys on upload' END
    WHEN 'platform' THEN CASE (i * 3) % 6
      WHEN 0 THEN 'Bump Go toolchain' WHEN 1 THEN 'Terraform: tighten IAM for workers'
      WHEN 2 THEN 'Add alert for queue backlog' WHEN 3 THEN 'Rotate staging secrets'
      WHEN 4 THEN 'Bump base images' ELSE 'Split CI into parallel jobs' END
    ELSE CASE i % 3 WHEN 0 THEN 'Keyboard shortcut help' WHEN 1 THEN 'Weekly digest email' ELSE 'Tidy README' END
  END AS title
FROM shaped;

INSERT INTO prs (link, repo, number, title, requester, project_id, priority, status,
                 created_at, updated_at, picked_at, closed_at)
SELECT
  'https://github.com/' || repo || '/pull/' || number,
  repo, number, title, requester,
  (SELECT id FROM projects WHERE name = h.project),
  priority, status, created, closed,
  CASE WHEN rounds > 0 THEN strftime('%Y-%m-%dT%H:%M:%SZ', created, printf('+%d seconds', wait)) END,
  closed
FROM h;

CREATE TEMP TABLE hp AS
SELECT h.*, p.id AS pr_id FROM h JOIN prs p ON p.repo = h.repo AND p.number = h.number AND p.closed_at = h.closed;

-- One review stretch per round k: it starts after the wait and the earlier
-- rounds, and ends in a comment (more rounds follow) or the close.
CREATE TEMP TABLE hr AS
WITH RECURSIVE k(k) AS (SELECT 1 UNION ALL SELECT k + 1 FROM k WHERE k < 3)
SELECT hp.pr_id, hp.status, k.k, hp.rounds, hp.review, hp.author,
  strftime('%Y-%m-%dT%H:%M:%SZ', hp.created,
    printf('+%d seconds', hp.wait + (k.k - 1) * (hp.review + hp.author))) AS start
FROM hp JOIN k ON k.k <= hp.rounds;

INSERT INTO events (pr_id, type, from_status, to_status, data, note, created_at)
SELECT pr_id, 'added', NULL, 'queued', '{}', '', created FROM hp
UNION ALL
SELECT pr_id, CASE WHEN k = 1 THEN 'picked' ELSE 'resumed' END,
  CASE WHEN k = 1 THEN 'queued' ELSE 'waiting_on_author' END, 'reviewing', '{}', '', start FROM hr
UNION ALL
SELECT pr_id, 'commented', 'reviewing', 'waiting_on_author', '{}', '',
  strftime('%Y-%m-%dT%H:%M:%SZ', start, printf('+%d seconds', review)) FROM hr WHERE k < rounds
UNION ALL
SELECT pr_id, CASE status WHEN 'done' THEN 'done' ELSE 'dropped' END,
  CASE WHEN rounds = 0 THEN 'queued' ELSE 'reviewing' END, status, '{}', '', closed FROM hp;

DROP TABLE hr;
DROP TABLE hp;
DROP TABLE h;
