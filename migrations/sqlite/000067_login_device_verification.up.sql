-- SQLite mirror of versioned migration 000152.
CREATE TABLE IF NOT EXISTS trusted_login_devices (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    device_hash CHAR(64) NOT NULL,
    first_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (user_id, device_hash)
);
CREATE INDEX IF NOT EXISTS idx_trusted_login_devices_user
    ON trusted_login_devices (user_id);

CREATE TABLE IF NOT EXISTS login_verification_challenges (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    device_hash CHAR(64) NOT NULL,
    code_salt CHAR(32) NOT NULL,
    code_hash CHAR(64) NOT NULL,
    expires_at DATETIME NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    consumed_at DATETIME NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_login_verification_challenges_device
    ON login_verification_challenges (user_id, device_hash);
CREATE INDEX IF NOT EXISTS idx_login_verification_challenges_expires
    ON login_verification_challenges (expires_at);
