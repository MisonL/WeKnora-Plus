-- Migration: 000144_session_generation
-- User-level credential generation. Every token row records the generation
-- of its user at issuance; validation rejects tokens older than the user's
-- current generation. Bulk revocation (password reset, disable, logout)
-- bumps the generation atomically with revoking rows, so a session minted
-- by a rotation that raced the revoke is rejected even though its row was
-- inserted after the revoke statement's snapshot.
ALTER TABLE users ADD COLUMN IF NOT EXISTS sessions_generation BIGINT NOT NULL DEFAULT 0;
ALTER TABLE auth_tokens ADD COLUMN IF NOT EXISTS generation BIGINT NOT NULL DEFAULT 0;
