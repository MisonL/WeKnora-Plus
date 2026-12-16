-- Server-side parity with versioned migration 000148.
ALTER TABLE tenant_api_keys ADD COLUMN rate_limit_per_minute INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tenant_api_keys ADD COLUMN daily_quota INTEGER NOT NULL DEFAULT 0;
