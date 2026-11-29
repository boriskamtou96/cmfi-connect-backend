-- How many members prayed each retreat of a day (GET /v1/prayer/retreats/presence)
-- counts by day and moment, across all members: an index to keep it quick.
CREATE INDEX IF NOT EXISTS prayer_retreats_day_moment_idx ON prayer_retreats (day, moment);
