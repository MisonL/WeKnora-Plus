-- Server-side parity with versioned migration 000144.
ALTER TABLE users ADD COLUMN sessions_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE auth_tokens ADD COLUMN generation INTEGER NOT NULL DEFAULT 0;
