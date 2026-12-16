-- Migration: 000147_tenant_api_key_agent_binding
-- Binds a tenant API key to at most one custom agent. An empty value means no
-- binding, so every existing key keeps its current reach. The conversation
-- path enforces the binding (an omitted agent_id resolves to the bound agent,
-- a different agent is rejected), which lets an integration consume one
-- assistant without access to the workspace's other agents.
ALTER TABLE tenant_api_keys
    ADD COLUMN IF NOT EXISTS agent_id VARCHAR(64) NOT NULL DEFAULT '';