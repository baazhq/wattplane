-- Inventory schema, version 24: many real sites.
--
-- A real site has GPU servers, settings, tokens, readings, limits and a
-- cap of its own. Every row that belongs to a site says which, in
-- site_id: the id of its row in sites. Zero is the simulated side: the
-- servers that carry the install's own token, the stored settings and
-- everything the simulated sites share. Every row stored before this is
-- the simulated side's.
--
-- site_id is not a foreign key, because zero names no row. DeleteSite
-- removes a real site's rows from each table itself.
--
-- The tables that grow with time have an index that starts with site_id
-- and then the time, so the rows of one site older than a given time can
-- be deleted without reading the whole table:
--
--   gpu_samples         (site_id, recorded_at)
--   node_power_samples  (site_id, recorded_at)
--   supply_readings     (site_id, read_at), and inverter_readings goes
--                       with its reading
--   decisions           (site_id, decided_at)
--   recommendations     (site_id, created_at)
--   outside_budgets     (site_id, id)
--
-- Nothing deletes them yet.

-- An install that has a real site while limits are being set on real GPUs
-- is not upgraded: after it those GPU servers would be the simulated
-- side's, which follows the simulator.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM settings WHERE key = 'site.source' AND value = 'live')
        AND EXISTS (SELECT 1 FROM settings WHERE key = 'agent.limit_mode' AND value = 'autonomous')
        AND EXISTS (SELECT 1 FROM nodes WHERE NOT coalesce(simulated_power, false)) THEN
        RAISE EXCEPTION 'a real site has limits being set on real GPUs: stop setting limits with the version before this one, then upgrade';
    END IF;
END $$;

-- A site is real or simulated and never changes. A real site is never the
-- open one: open, and the settings kept aside in the row, are for
-- simulated sites.
ALTER TABLE sites
    ADD COLUMN real boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT sites_real_not_open CHECK (NOT (real AND open));

-- One row per setting stored for a real site, every key and not only the
-- ones that start with "site.". The settings table stays the simulated
-- side's.
CREATE TABLE site_settings (
    site_id    bigint      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    key        text        NOT NULL CHECK (key <> ''),
    value      text        NOT NULL CHECK (value <> ''),
    updated_at timestamptz NOT NULL,

    PRIMARY KEY (site_id, key)
);

-- A real site made before this was the open site, with its settings in
-- the settings table. It becomes a real site with every stored setting as
-- its own. The settings of the site go from the simulated side; the others
-- stay there too. Its GPU servers carried the install's token, so they
-- stay on the simulated side until their agents are installed again with
-- the site's token.
INSERT INTO site_settings (site_id, key, value, updated_at)
SELECT s.id, st.key, st.value, st.updated_at
FROM sites s CROSS JOIN settings st
WHERE s.open AND EXISTS (SELECT 1 FROM settings WHERE key = 'site.source' AND value = 'live');

DELETE FROM settings
WHERE key LIKE 'site.%'
    AND EXISTS (SELECT 1 FROM site_settings WHERE key = 'site.source' AND value = 'live');

UPDATE sites SET open = false, real = true, settings = '{}'
WHERE id IN (SELECT site_id FROM site_settings WHERE key = 'site.source' AND value = 'live');

-- What each site's loop of the site controller runs with.
ALTER TABLE running_settings
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    DROP CONSTRAINT running_settings_pkey,
    ADD PRIMARY KEY (site_id, key);

-- A token for the agents of each real site, and a token for its cap. The
-- row of site 0 is the install's own token, for the simulated side: it has
-- no cap token here, because the install's is in the inventory manager's
-- configuration.
ALTER TABLE site_tokens
    DROP CONSTRAINT site_tokens_pkey,
    DROP CONSTRAINT site_tokens_id_check,
    DROP COLUMN id,
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    ADD COLUMN kind text NOT NULL DEFAULT 'agent' CHECK (kind IN ('agent', 'cap')),
    ADD PRIMARY KEY (site_id, kind);

-- A GPU server registers at a site: two sites may each have a server of
-- the same cluster and name. left_at is set when the server's GPUs
-- registered at another site: the row stays for its history, and no list
-- shows it.
ALTER TABLE nodes
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    ADD COLUMN left_at timestamptz,
    DROP CONSTRAINT nodes_cluster_name_key;

CREATE UNIQUE INDEX nodes_site_cluster_name_idx ON nodes (site_id, cluster, name) WHERE left_at IS NULL;

-- A GPU stays one row for its UUID, on one server: it is never in two
-- sites. Its history is kept by the site it was written for, so the
-- history rows no longer hold the GPU's row in place.
ALTER TABLE gpu_samples
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    DROP CONSTRAINT gpu_samples_gpu_uuid_fkey;

DROP INDEX gpu_samples_recorded_at_idx;
CREATE INDEX gpu_samples_site_recorded_at_idx ON gpu_samples (site_id, recorded_at DESC, id DESC);

ALTER TABLE node_power_samples
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0;

DROP INDEX node_power_samples_recorded_at_idx;
CREATE INDEX node_power_samples_site_recorded_at_idx ON node_power_samples (site_id, recorded_at DESC, id DESC);

ALTER TABLE supply_readings
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0;

DROP INDEX supply_readings_read_at_idx;
CREATE INDEX supply_readings_site_read_at_idx ON supply_readings (site_id, read_at DESC, id DESC);

ALTER TABLE decisions
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    DROP CONSTRAINT decisions_gpu_uuid_fkey;

DROP INDEX decisions_decided_at_idx;
CREATE INDEX decisions_site_decided_at_idx ON decisions (site_id, decided_at DESC, id DESC);

ALTER TABLE recommendations
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    DROP CONSTRAINT recommendations_gpu_uuid_fkey;

DROP INDEX recommendations_created_at_idx;
CREATE INDEX recommendations_site_created_at_idx ON recommendations (site_id, created_at DESC, id DESC);

-- A cap from outside is for one site.
ALTER TABLE outside_budgets
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0;

CREATE INDEX outside_budgets_site_idx ON outside_budgets (site_id, id DESC);

-- One row for each real site and one, of site 0, for the simulated side:
-- when that site's loop of the site controller last completed a tick. A
-- site's agents keep their limits only while its row keeps moving.
ALTER TABLE control_state
    DROP CONSTRAINT control_state_pkey,
    DROP CONSTRAINT control_state_id_check,
    DROP COLUMN id,
    ADD COLUMN site_id bigint NOT NULL DEFAULT 0,
    ADD PRIMARY KEY (site_id);
