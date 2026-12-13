DROP INDEX IF EXISTS uq_email_verification_tokens_active_user;
DROP INDEX IF EXISTS idx_email_verification_tokens_expires;
DROP INDEX IF EXISTS idx_email_verification_tokens_user;
DROP TABLE IF EXISTS email_verification_tokens;
ALTER TABLE users DROP COLUMN IF EXISTS email_verified_at;
