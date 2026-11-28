DROP TABLE IF EXISTS sign_in_attempts;
DROP INDEX IF EXISTS challenge_attempts_ip_created_at_idx;
DROP INDEX IF EXISTS admin_audit_log_ip_created_at_idx;
ALTER TABLE challenge_attempts DROP COLUMN IF EXISTS ip;
ALTER TABLE admin_audit_log DROP COLUMN IF EXISTS ip;
