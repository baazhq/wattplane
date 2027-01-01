-- Inventory schema, version 18: the place a replay ran on.
--
-- Where the GPUs were, as the site was set up when the run started: a
-- rack, a room, a venue, a shared connection, or a site with solar panels
-- and a battery. Only the console's wording goes by it. Empty for a run
-- stored before this: its place is then the one that matches site_kind.
ALTER TABLE replay_runs
    ADD COLUMN site_place text NOT NULL DEFAULT ''
        CHECK (site_place IN ('', 'rack', 'room', 'venue', 'shared', 'solar_battery'));
