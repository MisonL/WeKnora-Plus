-- Migration: 000146_email_verification
-- Opt-in email ownership verification for local password accounts
-- (auth.require_email_verification). users.email_verified_at records the
-- proof; accounts that already exist are grandfathered so enabling the
-- gate locks nobody out. email_verification_tokens mirror
-- password_reset_tokens: only the SHA-256 hex of the emailed token is
-- stored, each row is single-use, and the partial unique index allows at
-- most one live link per user.
--
-- TIMESTAMPTZ, not TIMESTAMP: the service writes time.Now() values that
-- carry the process's local offset (UTC+8 in Nora). A plain TIMESTAMP
-- column drops the offset on write and pgx decodes the naive value as UTC,
-- stretching a 24-hour link to 32+ hours (same trap as 000143).
-- A lock wait here means another session holds the users table; fail fast so
-- the operator notices instead of a deploy hanging (large deployments mutate
-- out-of-band, see the backfill note below).
SET LOCAL lock_timeout = '15s';
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_name = 'users' AND column_name = 'email_verified_at'
    ) THEN
        ALTER TABLE users ADD COLUMN email_verified_at TIMESTAMPTZ NULL;
        -- Grandfather pre-existing accounts: they registered before the
        -- feature existed and have no way to verify retroactively.
        -- This runs inside the migration's single transaction, so a very
        -- large users table holds the update until commit; deployments at
        -- that scale should run migrations out-of-band (AUTO_MIGRATE=false)
        -- and backfill in batches of their own choosing. Nora's tables are
        -- O(10) rows, where one statement is the simplest correct form.
        UPDATE users SET email_verified_at = COALESCE(created_at, CURRENT_TIMESTAMP);
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS email_verification_tokens (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    token_hash CHAR(64) NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_email_verification_tokens_user ON email_verification_tokens (user_id);
CREATE INDEX IF NOT EXISTS idx_email_verification_tokens_expires ON email_verification_tokens (expires_at);
-- At most one live link per user, enforced by the database: two concurrent
-- first-time requests can both retire zero rows (each statement's snapshot
-- predates the other's INSERT), and only this index stops both inserts.
CREATE UNIQUE INDEX IF NOT EXISTS uq_email_verification_tokens_active_user
    ON email_verification_tokens (user_id) WHERE consumed_at IS NULL;
