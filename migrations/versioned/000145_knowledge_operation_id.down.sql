DROP INDEX IF EXISTS uq_knowledges_tenant_operation;
ALTER TABLE knowledges DROP COLUMN IF EXISTS operation_id;
