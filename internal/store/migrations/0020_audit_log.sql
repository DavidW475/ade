-- Audit log (M15, #144): who did what. Append-only; only the retention cleanup deletes entries.
-- No foreign keys: entries outlive the users, projects and workspaces they name.
CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ts         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    -- user | token | owner | policy | system
    actor_kind TEXT NOT NULL,
    -- user name (user, token), empty otherwise
    actor      TEXT NOT NULL DEFAULT '',
    -- e.g. workspace.merge, credential.set, approval.decide
    action     TEXT NOT NULL,
    -- the object, e.g. workspace:abc123 or user:alice
    object     TEXT NOT NULL DEFAULT '',
    project_id TEXT NOT NULL DEFAULT '',
    -- JSON object; never secret values
    details    TEXT NOT NULL DEFAULT '{}',
    ip         TEXT NOT NULL DEFAULT ''
);

CREATE INDEX audit_log_ts ON audit_log (ts);
CREATE INDEX audit_log_project ON audit_log (project_id, id);
