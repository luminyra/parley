-- Keep existing meetings on the original RTC server.
ALTER TABLE parley_sessions ADD COLUMN rtc_node text NOT NULL DEFAULT 'default';
