CREATE TABLE IF NOT EXISTS families (
 id TEXT PRIMARY KEY, name TEXT NOT NULL CHECK (length(trim(name)) > 0), status TEXT NOT NULL CHECK (length(trim(status)) > 0),
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS email_routes (
 email TEXT PRIMARY KEY CHECK (length(trim(email)) > 0), family_id TEXT NOT NULL REFERENCES families(id), user_id TEXT NOT NULL CHECK (length(trim(user_id)) > 0)
);
CREATE TABLE IF NOT EXISTS sso_routes (
 issuer TEXT NOT NULL CHECK (length(trim(issuer)) > 0), subject TEXT NOT NULL CHECK (length(trim(subject)) > 0), family_id TEXT NOT NULL REFERENCES families(id), user_id TEXT NOT NULL CHECK (length(trim(user_id)) > 0),
 PRIMARY KEY (issuer, subject)
);
CREATE TABLE IF NOT EXISTS instance_admins (
 family_id TEXT NOT NULL REFERENCES families(id), user_id TEXT NOT NULL CHECK (length(trim(user_id)) > 0), PRIMARY KEY (family_id, user_id)
);
CREATE TABLE IF NOT EXISTS openwarnings_state (
 id INTEGER PRIMARY KEY CHECK (id = 1), enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
 active_dir TEXT NOT NULL DEFAULT '', installed_version TEXT NOT NULL DEFAULT '', schema_version TEXT NOT NULL DEFAULT '',
 taxonomy_version TEXT NOT NULL DEFAULT '', generated_at TEXT NOT NULL DEFAULT '', contribute_url TEXT NOT NULL DEFAULT '',
 sqlite_sha256 TEXT NOT NULL DEFAULT '', taxonomy_sha256 TEXT NOT NULL DEFAULT '', notice_sha256 TEXT NOT NULL DEFAULT '',
 counts_json TEXT NOT NULL DEFAULT '{}', last_checked_at INTEGER NOT NULL DEFAULT 0, last_synced_at INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT 0
);
INSERT INTO openwarnings_state (id) VALUES (1) ON CONFLICT (id) DO NOTHING;
