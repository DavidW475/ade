-- Nodes of a hub (M16, #147, ADR-047): machines that dial the hub and run work.
CREATE TABLE nodes (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL UNIQUE,
    -- active | draining (no new work) | revoked (certificate no longer accepted)
    status       TEXT NOT NULL DEFAULT 'active',
    -- serial of the only client certificate accepted for the node (hex)
    cert_serial  TEXT NOT NULL,
    cert_expires TEXT NOT NULL,
    -- what the node reported in its last hello (JSON)
    capabilities TEXT NOT NULL DEFAULT '{}',
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    last_seen    TEXT
);

-- Enrollment tokens (single use, short-lived); only the SHA-256 of the secret is stored.
CREATE TABLE node_tokens (
    token_hash TEXT PRIMARY KEY,
    -- name the node gets ('' = the node chooses)
    name       TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    expires_at TEXT NOT NULL,
    used_at    TEXT
);
