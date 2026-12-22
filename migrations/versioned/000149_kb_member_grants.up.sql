-- Migration: 000149_kb_member_grants
-- Knowledge bases gain an access mode. The default 'workspace' keeps today's
-- behavior (every member of the owning workspace can read the KB). A KB can be
-- switched to 'restricted', where only workspace Admin/Owner, the creator and
-- members listed in kb_grants may read it. Cross-tenant sharing still uses
-- kb_shares and is unaffected.
ALTER TABLE knowledge_bases
    ADD COLUMN IF NOT EXISTS access_mode VARCHAR(16) NOT NULL DEFAULT 'workspace';

CREATE TABLE IF NOT EXISTS kb_grants (
    id VARCHAR(36) PRIMARY KEY,
    knowledge_base_id VARCHAR(36) NOT NULL,
    tenant_id BIGINT NOT NULL,
    user_id VARCHAR(36) NOT NULL,
    permission VARCHAR(32) NOT NULL DEFAULT 'viewer',
    created_by VARCHAR(36) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS kb_grants_kb ON kb_grants(knowledge_base_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS kb_grants_user ON kb_grants(tenant_id, user_id) WHERE deleted_at IS NULL;
-- One live grant per (knowledge base, member); a revoked grant is soft-deleted
-- so the same member can be granted again later.
CREATE UNIQUE INDEX IF NOT EXISTS kb_grants_kb_user ON kb_grants(knowledge_base_id, user_id) WHERE deleted_at IS NULL;
