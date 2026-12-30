-- Each move of a room to another RTC node starts a new epoch. Binaries that do
-- not know the column never move a room, so they cannot leave it stale.
ALTER TABLE parley_sessions ADD COLUMN media_epoch bigint NOT NULL DEFAULT 1;

-- What the control plane last observed of each node, shared by its replicas.
CREATE TABLE parley_rtc_nodes (
 name text PRIMARY KEY,
 checked_at timestamptz NOT NULL DEFAULT now(),
 failing_since timestamptz, -- first failed check since the last good one
 capacity integer, draining boolean NOT NULL DEFAULT false
);

-- Rooms moved off a node that did not answer. If the node returns, it may still
-- hold them, so they are closed there before anything else trusts it with them.
CREATE TABLE parley_moved_rooms (
 session_id uuid NOT NULL REFERENCES parley_sessions(id), media_epoch bigint NOT NULL,
 rtc_node text NOT NULL, managed boolean NOT NULL, moved_at timestamptz NOT NULL DEFAULT now(),
 cleanup_after timestamptz NOT NULL DEFAULT now(), cleanup_attempts integer NOT NULL DEFAULT 0,
 PRIMARY KEY(session_id,media_epoch)
);
CREATE INDEX parley_moved_rooms_due ON parley_moved_rooms(rtc_node,cleanup_after);
