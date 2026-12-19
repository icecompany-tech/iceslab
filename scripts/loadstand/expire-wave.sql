-- Mark exactly N deterministic synthetic active users as expired candidates.
-- The scheduler performs the status transition and its membership effects.
--   psql -v wave=1000 -f expire-wave.sql
\set ON_ERROR_STOP on

BEGIN;
CREATE TEMP TABLE _loadstand_args (
  wave bigint CHECK (wave > 0)
) ON COMMIT DROP;
INSERT INTO _loadstand_args(wave) VALUES (:'wave'::bigint);

CREATE TEMP TABLE _loadstand_db_guard (
  ok boolean CHECK (ok IS TRUE)
) ON COMMIT DROP;
INSERT INTO _loadstand_db_guard(ok)
SELECT current_database() = 'iceslab_b2' AND to_regnamespace('b2') IS NOT NULL;

SELECT pg_advisory_xact_lock(hashtextextended('iceslab.loadstand.expire-wave', 0));

WITH candidates AS (
  SELECT u.id
  FROM users u
  WHERE u.username ~ '^b2u[0-9]+$'
    AND u.id = md5('b2-user-' || substring(u.username FROM 4))::uuid
    AND u.status = 'active'
    AND u.deleted_at IS NULL
    AND (u.expire_at IS NULL OR u.expire_at > CURRENT_TIMESTAMP)
  ORDER BY substring(u.username FROM 4)::bigint
  LIMIT (SELECT wave FROM _loadstand_args)
  FOR UPDATE
), changed AS (
  UPDATE users u
  SET expire_at = CURRENT_TIMESTAMP - interval '1 minute'
  FROM candidates c
  WHERE u.id = c.id
  RETURNING u.id
)
INSERT INTO _loadstand_db_guard(ok)
SELECT count(*) = (SELECT wave FROM _loadstand_args) FROM changed;

COMMIT;
