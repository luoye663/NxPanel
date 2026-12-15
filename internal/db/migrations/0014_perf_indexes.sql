-- High-frequency query performance indexes.
-- Append-only migration following internal/db/migrations numbering.

CREATE INDEX IF NOT EXISTS idx_login_audit_ip_failed
  ON login_audit(ip, created_at)
  WHERE success = 0;

CREATE INDEX IF NOT EXISTS idx_operations_status_action
  ON operations(status, action);

CREATE INDEX IF NOT EXISTS idx_operations_target_action_created
  ON operations(target_type, action, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_site_ssl_cert_store_id
  ON site_ssl(cert_store_id);

CREATE INDEX IF NOT EXISTS idx_site_ssl_cert_path
  ON site_ssl(cert_path);
