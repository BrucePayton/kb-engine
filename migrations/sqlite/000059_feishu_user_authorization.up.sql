CREATE TABLE IF NOT EXISTS feishu_oauth_apps (
    id TEXT PRIMARY KEY, tenant_id INTEGER NOT NULL, name TEXT NOT NULL,
    brand TEXT NOT NULL DEFAULT 'feishu', app_id TEXT NOT NULL, app_secret TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_feishu_oauth_apps_tenant_app ON feishu_oauth_apps(tenant_id, app_id);

CREATE TABLE IF NOT EXISTS feishu_user_authorizations (
    id TEXT PRIMARY KEY, tenant_id INTEGER NOT NULL, user_id TEXT NOT NULL,
    oauth_app_id TEXT NOT NULL, open_id TEXT NOT NULL, user_name TEXT NOT NULL DEFAULT '',
    access_token TEXT NOT NULL, refresh_token TEXT NOT NULL DEFAULT '', granted_scopes TEXT NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL, refresh_expires_at DATETIME, status TEXT NOT NULL DEFAULT 'active',
    refresh_lease_id TEXT, refresh_lease_until DATETIME, last_verified_at DATETIME, revoked_at DATETIME,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (oauth_app_id) REFERENCES feishu_oauth_apps(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_feishu_user_auth_subject ON feishu_user_authorizations(tenant_id, user_id, oauth_app_id, open_id);
CREATE INDEX IF NOT EXISTS idx_feishu_user_auth_tenant_user ON feishu_user_authorizations(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_feishu_user_auth_status ON feishu_user_authorizations(status);

CREATE TABLE IF NOT EXISTS feishu_oauth_attempts (
    id TEXT PRIMARY KEY, tenant_id INTEGER NOT NULL, user_id TEXT NOT NULL, oauth_app_id TEXT NOT NULL,
    device_code TEXT NOT NULL, user_code TEXT NOT NULL, verification_url TEXT NOT NULL,
    requested_scopes TEXT NOT NULL, poll_interval INTEGER NOT NULL DEFAULT 5,
    status TEXT NOT NULL DEFAULT 'pending', expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (oauth_app_id) REFERENCES feishu_oauth_apps(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_feishu_oauth_attempt_owner ON feishu_oauth_attempts(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_feishu_oauth_attempt_expiry ON feishu_oauth_attempts(expires_at);
