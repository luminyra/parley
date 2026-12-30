-- Retry each ended room on its own schedule, so rooms of a lost node cannot
-- occupy every cleanup pass. Older binaries ignore both columns.
ALTER TABLE parley_sessions ADD COLUMN cleanup_after timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN cleanup_attempts integer NOT NULL DEFAULT 0;
