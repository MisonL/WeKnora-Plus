DROP INDEX IF EXISTS uq_knowledges_tenant_operation;
-- Drop the column as well: keeping it made up -> down -> up fail with
-- "duplicate column name". SQLite 3.35+ supports DROP COLUMN; the bundled
-- drivers (mattn/modernc) are well past that. The pre-000145 shape is
-- restored exactly, so a subsequent Up re-adds the column cleanly.
ALTER TABLE knowledges DROP COLUMN operation_id;
