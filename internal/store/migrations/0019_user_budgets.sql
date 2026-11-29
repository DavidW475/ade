-- Budgets and usage per user (M15, #142).

-- Cost limits of a user in USD (0: none), set by admins. They count all sessions the user
-- started, over all projects; days and months in UTC.
ALTER TABLE users ADD COLUMN daily_budget_usd REAL NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN monthly_budget_usd REAL NOT NULL DEFAULT 0;

-- After an admin approved an exceeded user budget: up to these costs of the user (today or
-- this month) the session may go on.
ALTER TABLE sessions ADD COLUMN user_daily_allow_usd REAL NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN user_monthly_allow_usd REAL NOT NULL DEFAULT 0;

-- Name of the user whose session caused the usage ('' = the owner, the daemon or a trigger).
-- Stored with the entry, so the attribution stays when the session is deleted.
ALTER TABLE usage ADD COLUMN user_name TEXT NOT NULL DEFAULT '';
UPDATE usage SET user_name = COALESCE((SELECT created_by FROM sessions WHERE sessions.id = usage.session_id), '')
    WHERE session_id != '';
CREATE INDEX usage_user ON usage (user_name, ts);
