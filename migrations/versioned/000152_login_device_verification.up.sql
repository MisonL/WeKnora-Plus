-- New-device login verification (#17 phase 3, phase 1).
-- Trusted devices are keyed by a digest of the served device cookie; the
-- challenge row binds the code to one (user, device) pair and is replaced by
-- the next sign-in from that device.
CREATE TABLE IF NOT EXISTS trusted_login_devices (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    device_hash CHAR(64) NOT NULL,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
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
    expires_at TIMESTAMPTZ NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_login_verification_challenges_device
    ON login_verification_challenges (user_id, device_hash);
CREATE INDEX IF NOT EXISTS idx_login_verification_challenges_expires
    ON login_verification_challenges (expires_at);
-- At most one redeemable challenge per (account, device); concurrent sign-ins
-- race through ReplaceChallenge, and the loser's insert must fail here rather
-- than leave two live codes.
CREATE UNIQUE INDEX IF NOT EXISTS uq_login_verification_challenges_live
    ON login_verification_challenges (user_id, device_hash) WHERE consumed_at IS NULL;
