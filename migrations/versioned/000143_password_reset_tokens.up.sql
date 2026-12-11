-- Migration: 000143_password_reset_tokens
-- Self-service password reset. Only the SHA-256 of the emailed token is
-- stored; consumed_at makes each token single-use, and rows past
-- expires_at are pruned opportunistically by the service.
--
-- TIMESTAMPTZ, not TIMESTAMP: the service writes time.Now() values that
-- carry the process's local offset (UTC+8 in Nora). A plain TIMESTAMP
-- column drops the offset on write and pgx decodes the naive value as UTC,
-- which stretches a 30-minute link to 8+ hours. With TIMESTAMPTZ the
-- instant round-trips exactly.
CREATE TABLE IF NOT EXISTS password_reset_tokens (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    token_hash CHAR(64) NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_password_reset_tokens_user ON password_reset_tokens (user_id);
CREATE INDEX IF NOT EXISTS idx_password_reset_tokens_expires ON password_reset_tokens (expires_at);
-- At most one live link per user, enforced by the database: two concurrent
-- first-time requests can both retire zero rows (each statement's snapshot
-- predates the other's INSERT), and only this index stops both inserts.
CREATE UNIQUE INDEX IF NOT EXISTS uq_password_reset_tokens_active_user
    ON password_reset_tokens (user_id) WHERE consumed_at IS NULL;
