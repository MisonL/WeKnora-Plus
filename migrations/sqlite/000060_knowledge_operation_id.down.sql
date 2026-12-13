DROP INDEX IF EXISTS uq_knowledges_tenant_operation;
-- SQLite has no DROP COLUMN before 3.35; the app treats a missing column as
-- "no operation ids recorded", which is exactly the pre-000145 behaviour.
