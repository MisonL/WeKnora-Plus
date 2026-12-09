-- Server-side parity with versioned migration 000143. Only the SHA-256 of
-- the emailed token is stored; consumed_at makes each token single-use.
CREATE TABLE IF NOT EXISTS password_reset_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    expires_at DATETIME NOT NULL,
    consumed_at DATETIME NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_password_reset_tokens_user ON password_reset_tokens (user_id);
CREATE INDEX IF NOT EXISTS idx_password_reset_tokens_expires ON password_reset_tokens (expires_at);
-- At most one live link per user (see the Postgres migration for why).
CREATE UNIQUE INDEX IF NOT EXISTS uq_password_reset_tokens_active_user
    ON password_reset_tokens (user_id) WHERE consumed_at IS NULL;
