-- The MCP client through which an AI made a change for the operator. Empty for a
-- change made in the console, as all were before.
ALTER TABLE parley_setting_changes ADD COLUMN via text NOT NULL DEFAULT '';
