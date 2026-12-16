-- Server-side parity with versioned migration 000145.
ALTER TABLE knowledges ADD COLUMN operation_id VARCHAR(64);
CREATE UNIQUE INDEX IF NOT EXISTS uq_knowledges_tenant_operation
    ON knowledges (tenant_id, operation_id)
    WHERE operation_id IS NOT NULL AND operation_id <> '' AND deleted_at IS NULL;
