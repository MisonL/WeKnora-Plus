ALTER TABLE auth_tokens DROP COLUMN IF EXISTS generation;
ALTER TABLE users DROP COLUMN IF EXISTS sessions_generation;
