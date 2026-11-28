-- Waiting for usage and rate limits (#126): a step with a role waits until wait_until, then
-- its session is resumed. waits counts the waits, waited_ms is the planned waiting time
-- (not counted as working time of the run).
ALTER TABLE run_steps ADD COLUMN wait_until TEXT;
ALTER TABLE run_steps ADD COLUMN waits INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_steps ADD COLUMN waited_ms INTEGER NOT NULL DEFAULT 0;
