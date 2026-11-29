-- Auto-merge (M14, #137): who decided an approval ('' = a human in the dashboard, 'policy' =
-- the auto_merge policy of the project) and daemon-wide settings such as the auto-merge pause.
ALTER TABLE approvals ADD COLUMN decided_by TEXT NOT NULL DEFAULT '';

CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
