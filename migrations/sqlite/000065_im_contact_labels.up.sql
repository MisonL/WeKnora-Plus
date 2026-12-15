-- Server-side parity with versioned migration 000150.
CREATE TABLE IF NOT EXISTS im_contact_labels (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id INTEGER NOT NULL,
    platform VARCHAR(32) NOT NULL,
    identity_hash VARCHAR(64) NOT NULL,
    display_name VARCHAR(128) NOT NULL,
    updated_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS im_contact_labels_identity
    ON im_contact_labels(tenant_id, platform, identity_hash);
