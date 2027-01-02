-- Add one complete UTC day of old subscription history to a disposable B-2
-- stand. The day is deliberately 92 days before the current UTC date, so it
-- is outside the 90-day retention window.
--   psql -v rows=7600000 -v active=148000 -f expired-history.sql
\set ON_ERROR_STOP on

BEGIN;
SET LOCAL TIME ZONE 'UTC';
SELECT CURRENT_DATE - 92 AS target_day \gset
CREATE TEMP TABLE _loadstand_args (
  rows bigint CHECK (rows > 0),
  active bigint CHECK (active > 0)
) ON COMMIT DROP;
INSERT INTO _loadstand_args(rows, active)
VALUES (:'rows'::bigint, :'active'::bigint);

CREATE TEMP TABLE _loadstand_db_guard (
  ok boolean CHECK (ok IS TRUE)
) ON COMMIT DROP;
INSERT INTO _loadstand_db_guard(ok)
SELECT current_database() = 'iceslab_b2' AND to_regnamespace('b2') IS NOT NULL;

SELECT pg_advisory_xact_lock(hashtextextended('iceslab.loadstand.expired-history', 0));

CREATE TEMP TABLE _loadstand_history_guard (
  ok boolean CHECK (ok IS TRUE)
) ON COMMIT DROP;

-- Require exactly the deterministic active b2u population: every expected
-- id/name must exist and no extra active deterministic b2u may be present.
INSERT INTO _loadstand_history_guard(ok)
SELECT count(*) = (SELECT active FROM _loadstand_args)
   AND bool_and(u.id = md5('b2-user-' || substring(u.username FROM 4))::uuid
                AND substring(u.username FROM 4)::bigint BETWEEN 1 AND (SELECT active FROM _loadstand_args))
FROM users u
WHERE u.username ~ '^b2u[1-9][0-9]*$' AND u.status = 'active' AND u.deleted_at IS NULL;

-- Do not append a second fixture to the same UTC date.
INSERT INTO _loadstand_history_guard(ok)
SELECT NOT EXISTS (
  SELECT 1
  FROM subscription_request_history
  WHERE requested_at >= (:'target_day'::date::timestamp AT TIME ZONE 'UTC')
    AND requested_at < ((:'target_day'::date + 1)::timestamp AT TIME ZONE 'UTC')
);

-- The fixture intentionally mirrors seed.sql's deterministic user selection.
-- Keep replica mode local to this transaction; it must never leak to a caller.
SET LOCAL session_replication_role = replica;
INSERT INTO subscription_request_history (user_id, request_ip, user_agent, requested_at)
  SELECT
    md5('b2-user-' || ((g.number * 7919) % a.active + 1))::uuid,
    '10.0.0.1',
    'Happ/3.8.1',
    ((:'target_day'::date::timestamp
      + ((g.number - 1)::numeric / a.rows::numeric) * interval '1 day') AT TIME ZONE 'UTC')
  FROM generate_series(1::bigint, (SELECT rows FROM _loadstand_args)) AS g(number)
  CROSS JOIN _loadstand_args a;

INSERT INTO _loadstand_history_guard(ok)
SELECT count(*) = (SELECT rows FROM _loadstand_args)
FROM subscription_request_history
WHERE requested_at >= (:'target_day'::date::timestamp AT TIME ZONE 'UTC')
  AND requested_at < ((:'target_day'::date + 1)::timestamp AT TIME ZONE 'UTC');

COMMIT;
