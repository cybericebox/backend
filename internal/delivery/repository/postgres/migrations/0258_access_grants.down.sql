DROP TRIGGER IF EXISTS event_managers_access_sync ON event_managers;
DROP FUNCTION IF EXISTS access_sync_event_manager();
DROP TRIGGER IF EXISTS users_access_sync ON users;
DROP FUNCTION IF EXISTS access_sync_user_role();
DROP TABLE IF EXISTS access_grant_log;
DROP TABLE IF EXISTS event_access_grants;
DROP TABLE IF EXISTS access_grants;
ALTER TABLE users DROP COLUMN IF EXISTS access_version;
