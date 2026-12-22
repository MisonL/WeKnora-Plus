-- Registration email OTP challenges. The address and code are persisted only
-- as digests, with a per-code random salt. Replacing the address row
-- supersedes its previous code without retaining a second active challenge.
CREATE TABLE IF NOT EXISTS registration_email_otps (
    id VARCHAR(36) PRIMARY KEY,
    address_hash CHAR(64) NOT NULL UNIQUE,
    code_salt CHAR(32) NOT NULL,
    code_hash CHAR(64) NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    send_times TEXT NOT NULL DEFAULT '[]',
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_registration_email_otps_expires
    ON registration_email_otps (expires_at);
