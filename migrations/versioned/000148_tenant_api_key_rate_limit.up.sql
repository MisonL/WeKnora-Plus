-- Migration: 000148_tenant_api_key_rate_limit
-- Per-key throttle for API keys. Both values are requests per window and 0
-- means unlimited, which keeps every existing key unchanged until an operator
-- sets a limit. Enforced by middleware.APIKeyRateLimit after the API-key gate.
ALTER TABLE tenant_api_keys
    ADD COLUMN IF NOT EXISTS rate_limit_per_minute INTEGER NOT NULL DEFAULT 0;

ALTER TABLE tenant_api_keys
    ADD COLUMN IF NOT EXISTS daily_quota INTEGER NOT NULL DEFAULT 0;
