-- State of the pull request ADE created for a workspace (#128): open, merged, closed;
-- mergeable, conflicting, unknown; checks success, failure, pending or '' (none).
ALTER TABLE workspaces ADD COLUMN pr_state TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN pr_mergeable TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN pr_checks TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN pr_checked_at TEXT;
