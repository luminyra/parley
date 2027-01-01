-- What operators set for the rooms of each app. The defaults are the limits
-- that the code had before, so an upgrade changes nothing.
ALTER TABLE parley_apps
 ADD COLUMN max_participants integer NOT NULL DEFAULT 100 CHECK(max_participants BETWEEN 2 AND 100),
 ADD COLUMN max_invitations integer NOT NULL DEFAULT 500 CHECK(max_invitations BETWEEN 1 AND 500),
 ADD COLUMN settings_revision bigint NOT NULL DEFAULT 1;

-- Whether the request left the capacity to Parley, so that a retry finds its
-- room after the app's limit has changed.
ALTER TABLE parley_sessions ADD COLUMN default_capacity boolean NOT NULL DEFAULT false;

-- Who changed the settings, and from what to what. Written with the change.
CREATE TABLE parley_setting_changes (
 app_id text NOT NULL REFERENCES parley_apps(id), revision bigint NOT NULL,
 changed_at timestamptz NOT NULL DEFAULT now(), actor text NOT NULL,
 old_participants integer NOT NULL, new_participants integer NOT NULL,
 old_invitations integer NOT NULL, new_invitations integer NOT NULL,
 PRIMARY KEY(app_id,revision)
);
