-- Server-side parity with versioned migration 000147.
ALTER TABLE tenant_api_keys ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';