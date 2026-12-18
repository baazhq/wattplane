-- Inventory schema, version 17: a replay on a grid connection.
--
-- A run keeps what powered the site it replayed. A run stored before this
-- was on a solar site. On a grid run the four sizes of a solar site are
-- zero, and the run keeps its connection limit, NULL if none was stored,
-- and the peak of the other load.
ALTER TABLE replay_runs
    ADD COLUMN site_kind          text             NOT NULL DEFAULT 'solar_battery'
        CHECK (site_kind IN ('solar_battery', 'grid')),
    ADD COLUMN connection_limit_w double precision CHECK (connection_limit_w > 0),
    ADD COLUMN other_load_peak_w  double precision NOT NULL DEFAULT 0 CHECK (other_load_peak_w >= 0),
    -- What a grid run came to. All NULL for a solar run, and until the run
    -- has ended.
    ADD COLUMN limit_readings       bigint,
    ADD COLUMN over_limit_readings  bigint,
    ADD COLUMN longest_over_seconds double precision,
    ADD COLUMN spare_energy_wh      double precision,
    ADD COLUMN compute_energy_wh    double precision,
    ADD COLUMN other_energy_wh      double precision;
