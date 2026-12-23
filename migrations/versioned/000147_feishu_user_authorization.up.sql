DO $$ BEGIN RAISE NOTICE '[Migration 000147] Creating Feishu delegated-user authorization tables...'; END $$;

CREATE TABLE IF NOT EXISTS feishu_oauth_apps (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    name VARCHAR(255) NOT NULL,
    brand VARCHAR(16) NOT NULL DEFAULT 'feishu',
    app_id VARCHAR(255) NOT NULL,
    app_secret TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_feishu_oauth_apps_tenant_app ON feishu_oauth_apps(tenant_id, app_id);

CREATE TABLE IF NOT EXISTS feishu_user_authorizations (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    user_id VARCHAR(512) NOT NULL,
    oauth_app_id VARCHAR(36) NOT NULL REFERENCES feishu_oauth_apps(id) ON DELETE CASCADE,
    open_id VARCHAR(255) NOT NULL,
    user_name VARCHAR(255) NOT NULL DEFAULT '',
    access_token TEXT NOT NULL,
    refresh_token TEXT NOT NULL DEFAULT '',
    granted_scopes TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMP WITH TIME ZONE NOT NULL,
    refresh_expires_at TIMESTAMP WITH TIME ZONE,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    refresh_lease_id VARCHAR(36),
    refresh_lease_until TIMESTAMP WITH TIME ZONE,
    last_verified_at TIMESTAMP WITH TIME ZONE,
    revoked_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_feishu_user_auth_subject ON feishu_user_authorizations(tenant_id, user_id, oauth_app_id, open_id);
CREATE INDEX IF NOT EXISTS idx_feishu_user_auth_tenant_user ON feishu_user_authorizations(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_feishu_user_auth_status ON feishu_user_authorizations(status);

CREATE TABLE IF NOT EXISTS feishu_oauth_attempts (
    id VARCHAR(36) PRIMARY KEY,
    tenant_id BIGINT NOT NULL,
    user_id VARCHAR(512) NOT NULL,
    oauth_app_id VARCHAR(36) NOT NULL REFERENCES feishu_oauth_apps(id) ON DELETE CASCADE,
    device_code TEXT NOT NULL,
    user_code VARCHAR(128) NOT NULL,
    verification_url TEXT NOT NULL,
    requested_scopes TEXT NOT NULL,
    poll_interval INTEGER NOT NULL DEFAULT 5,
    status VARCHAR(32) NOT NULL DEFAULT 'pending',
    expires_at TIMESTAMP WITH TIME ZONE NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_feishu_oauth_attempt_owner ON feishu_oauth_attempts(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_feishu_oauth_attempt_expiry ON feishu_oauth_attempts(expires_at);

DO $$ BEGIN RAISE NOTICE '[Migration 000147] Feishu delegated-user authorization tables ready'; END $$;
