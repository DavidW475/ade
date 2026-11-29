-- Project membership and ownership (M15, #141). Users see and control only projects they are
-- members of; admins and the machine's owner see everything.
CREATE TABLE project_members (
    project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role       TEXT NOT NULL,              -- maintainer, developer, viewer
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (project_id, user_id)
);
CREATE INDEX project_members_user ON project_members(user_id);

-- Who created a workspace, session or run ('' = the machine's owner or the daemon).
ALTER TABLE workspaces ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
