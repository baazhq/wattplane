-- Inventory schema, version 20: a grid run's overshoots on the wall clock.
--
-- longest_over_seconds is in the site's time, which a replay plays faster
-- than a day. How fast the site came back under its limit is the same on
-- a real site as in a replay, so a run also keeps how many stretches of
-- readings were over the limit, and the longest of them and all of them
-- together in seconds on the wall clock. NULL for a solar run, for a run
-- stored before this, and until the run has ended.
ALTER TABLE replay_runs
    ADD COLUMN overshoots                bigint,
    ADD COLUMN longest_over_wall_seconds double precision,
    ADD COLUMN over_wall_seconds         double precision;
