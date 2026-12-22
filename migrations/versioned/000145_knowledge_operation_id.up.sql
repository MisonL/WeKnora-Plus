-- Migration: 000145_knowledge_operation_id
-- Idempotent uploads. A client that times out mid-upload cannot know whether
-- the server stored the row; retrying blindly can create a second copy when
-- the first attempt stored the file but failed to enqueue its parse job
-- (failed rows are excluded from the file-hash duplicate check by design).
-- The client sends a stable X-Operation-ID per logical upload and reuses it
-- across retries; the server records it here and replays the existing row.
--
-- Partial unique index: historical rows have no operation id, and soft-deleted
-- rows must not block a fresh upload under a reused id.
ALTER TABLE knowledges ADD COLUMN IF NOT EXISTS operation_id VARCHAR(64);
CREATE UNIQUE INDEX IF NOT EXISTS uq_knowledges_tenant_operation
    ON knowledges (tenant_id, operation_id)
    WHERE operation_id IS NOT NULL AND operation_id <> '' AND deleted_at IS NULL;
