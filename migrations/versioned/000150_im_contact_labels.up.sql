-- Migration: 000150_im_contact_labels
-- Operator-assigned display names for channel-session senders (the channel
-- console shows encrypted WeCom open_userid values when the directory lookup
-- is unavailable or the member is out of the app's visible range). Keyed by a
-- hash of the platform identity so the raw open_userid is not stored.
CREATE TABLE IF NOT EXISTS im_contact_labels (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    platform VARCHAR(32) NOT NULL,
    identity_hash VARCHAR(64) NOT NULL,
    display_name VARCHAR(128) NOT NULL,
    updated_by VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS im_contact_labels_identity
    ON im_contact_labels(tenant_id, platform, identity_hash);
