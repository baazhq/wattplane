-- Inventory schema, version 19: several sites.
--
-- A site is a name, a type and its numbers: the settings whose key starts
-- with "site.". All sites run on the same GPU servers, so one at most is
-- open. The open site's settings are in the settings table, where every
-- service reads them, and its row's settings column is empty. The settings
-- of every other site are kept in its row, by key.
--
-- A replay run belongs to the site that was open when it started. A run
-- stored before this has no site until the first site is made from the
-- stored settings, which ListSites does.
CREATE TABLE sites (
    id         bigserial   PRIMARY KEY,
    open       boolean     NOT NULL DEFAULT false,
    settings   jsonb       NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL
);

-- One site at most is open.
CREATE UNIQUE INDEX sites_one_open ON sites (open) WHERE open;

ALTER TABLE replay_runs
    ADD COLUMN site_id bigint REFERENCES sites (id) ON DELETE CASCADE;

CREATE INDEX replay_runs_site ON replay_runs (site_id, started_at DESC);
