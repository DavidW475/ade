-- Retries of failed or canceled runs (#131): when, from which step, who.
CREATE TABLE run_retries (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id    TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    ts        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    -- step the run continued from, the status it had and who retried it ('' = the owner)
    from_step   TEXT NOT NULL,
    prev_status TEXT NOT NULL,
    prev_error  TEXT NOT NULL DEFAULT '',
    by_user     TEXT NOT NULL DEFAULT '',
    added_budget_usd REAL NOT NULL DEFAULT 0
);
CREATE INDEX run_retries_run ON run_retries (run_id, id);
