ALTER TABLE tenant_api_keys DROP COLUMN IF EXISTS daily_quota;
ALTER TABLE tenant_api_keys DROP COLUMN IF EXISTS rate_limit_per_minute;
