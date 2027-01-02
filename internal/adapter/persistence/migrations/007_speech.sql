-- Whether the application wants what is said in a managed room. The revision
-- orders its requests, so a node ignores one that arrives late.
ALTER TABLE parley_sessions ADD COLUMN speech boolean NOT NULL DEFAULT false,
 ADD COLUMN speech_revision bigint NOT NULL DEFAULT 0;
