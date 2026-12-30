-- cask:no-transaction
-- An interrupted concurrent build leaves an invalid index of the same name.
DROP INDEX CONCURRENTLY IF EXISTS parley_cleanup_due;
CREATE INDEX CONCURRENTLY parley_cleanup_due ON parley_sessions(rtc_node,cleanup_after) WHERE ended_at IS NOT NULL AND cleaned_at IS NULL;
