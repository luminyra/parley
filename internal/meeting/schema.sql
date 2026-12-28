CREATE TABLE IF NOT EXISTS parley_apps (
 id text PRIMARY KEY, key_hash bytea UNIQUE NOT NULL,
 max_open integer NOT NULL DEFAULT 20 CHECK(max_open > 0)
);
CREATE TABLE IF NOT EXISTS parley_sessions (
 id uuid PRIMARY KEY, meeting_id uuid UNIQUE NOT NULL, app_id text NOT NULL REFERENCES parley_apps(id),
 request_id text NOT NULL, title text NOT NULL, owner_id text NOT NULL,
 capacity integer NOT NULL CHECK(capacity BETWEEN 1 AND 100),
 created_at timestamptz NOT NULL DEFAULT now(), expires_at timestamptz NOT NULL DEFAULT now()+interval '24 hours',
 ended_at timestamptz, cleaned_at timestamptz, UNIQUE(app_id,request_id)
);
CREATE INDEX IF NOT EXISTS parley_open ON parley_sessions(app_id) WHERE ended_at IS NULL;
CREATE TABLE IF NOT EXISTS parley_guests (
 id uuid PRIMARY KEY, session_id uuid NOT NULL REFERENCES parley_sessions(id),
 invitation bytea UNIQUE, credential bytea UNIQUE, name text NOT NULL DEFAULT '',
 state text NOT NULL CHECK(state IN ('invited','waiting','admitted','denied')),
 invite_until timestamptz NOT NULL DEFAULT now()+interval '15 minutes'
);
CREATE INDEX IF NOT EXISTS parley_guests_session ON parley_guests(session_id,state);
-- One observed media connection, not a reservation or an invitation.
CREATE TABLE IF NOT EXISTS parley_presences (
 session_id uuid NOT NULL REFERENCES parley_sessions(id), sid text NOT NULL,
 identity text NOT NULL, joined_at timestamptz NOT NULL, left_at timestamptz,
 PRIMARY KEY(session_id,sid)
);
CREATE INDEX IF NOT EXISTS parley_sessions_usage ON parley_sessions(app_id,created_at);

-- Upgrade installations that originally had only the admission list. Deploy migration
-- before the new binary; existing admissions get a full reconnect window.
ALTER TABLE parley_sessions ADD COLUMN IF NOT EXISTS check_after timestamptz NOT NULL DEFAULT now(),
 ADD COLUMN IF NOT EXISTS media_started boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS missing_since timestamptz;
ALTER TABLE parley_guests ADD COLUMN IF NOT EXISTS muted boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS absent_since timestamptz DEFAULT now(),
 ADD COLUMN IF NOT EXISTS apply_after timestamptz;
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='parley_guests'::regclass AND conname='parley_guests_state_v2') THEN
   ALTER TABLE parley_guests DROP CONSTRAINT IF EXISTS parley_guests_state_check;
   ALTER TABLE parley_guests ADD CONSTRAINT parley_guests_state_v2 CHECK(state IN
    ('invited','waiting','admitted','denied','removing','removed','releasing'));
 END IF;
END $$;
CREATE INDEX IF NOT EXISTS parley_checks_due ON parley_sessions(check_after) WHERE ended_at IS NULL;
CREATE INDEX IF NOT EXISTS parley_guest_apply_due ON parley_guests(apply_after) WHERE apply_after IS NOT NULL;
ALTER TABLE parley_sessions ADD COLUMN IF NOT EXISTS all_muted boolean NOT NULL DEFAULT false;
ALTER TABLE parley_guests ADD COLUMN IF NOT EXISTS ticket_after timestamptz;
