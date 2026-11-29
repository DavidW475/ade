-- Credentials of users and projects (M15, #142): provider API keys and subscription tokens,
-- encrypted with AES-GCM under a key in data_dir (credentials.key). The API never returns them.
-- owner_kind: user or project; owner_id: the user's or project's ID; name: e.g. anthropic.
CREATE TABLE credentials (
    owner_kind TEXT NOT NULL,
    owner_id   TEXT NOT NULL,
    name       TEXT NOT NULL,
    key_id     TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (owner_kind, owner_id, name)
);

CREATE TRIGGER credentials_user_deleted AFTER DELETE ON users BEGIN
    DELETE FROM credentials WHERE owner_kind = 'user' AND owner_id = OLD.id;
END;

CREATE TRIGGER credentials_project_deleted AFTER DELETE ON projects BEGIN
    DELETE FROM credentials WHERE owner_kind = 'project' AND owner_id = OLD.id;
END;
