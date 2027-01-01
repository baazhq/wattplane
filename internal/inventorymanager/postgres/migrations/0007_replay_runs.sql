-- Inventory schema, version 7: the replays the console starts.
--
-- One row per replay. Written by CreateRun when the console starts one and
-- by UpdateRun as it goes and when it ends.
CREATE TABLE replay_runs (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- The trace's file name, and the name it is shown by.
    trace               text             NOT NULL CHECK (trace <> ''),
    title               text             NOT NULL,
    -- Site seconds per real second.
    speed               double precision NOT NULL CHECK (speed > 0),
    -- The site days replayed, and each day's share of the trace's sun in
    -- percent. An empty list plays every day as recorded.
    days                integer          NOT NULL CHECK (days >= 1),
    day_scale_pct       double precision[] NOT NULL DEFAULT '{}',
    -- The sizes of the site that was replayed.
    rated_ac_w          double precision NOT NULL,
    pv_peak_w           double precision NOT NULL,
    battery_capacity_wh double precision NOT NULL,
    battery_reserve_pct double precision NOT NULL,
    -- Real time. ended_at is NULL while the replay is going.
    started_at          timestamptz      NOT NULL,
    ended_at            timestamptz,
    -- The site time of the first and the latest supply reading of the run.
    first_site_time     timestamptz,
    last_site_time      timestamptz,
    outcome             text             NOT NULL
        CHECK (outcome IN ('running', 'finished', 'stopped', 'failed')),
    -- Why a failed run failed.
    failure             text             NOT NULL DEFAULT '',
    -- The settings the run changed, as {"key": "value"}: the values stored
    -- before it, which are stored again when it ends, and its own.
    settings_before     jsonb            NOT NULL DEFAULT '{}',
    settings_during     jsonb            NOT NULL DEFAULT '{}',
    -- What the run came to. All NULL until it has ended.
    readings             bigint,
    dark_seconds         double precision,
    gpu_energy_wh        double precision,
    firm_energy_wh       double precision,
    flexible_energy_wh   double precision,
    lowest_charge_pct    double precision,
    lowest_charge_at     timestamptz,
    budget_readings      bigint,
    over_budget_readings bigint,
    CHECK ((outcome = 'running') = (ended_at IS NULL))
);

-- One replay at a time.
CREATE UNIQUE INDEX replay_runs_one_running ON replay_runs ((true)) WHERE outcome = 'running';

CREATE INDEX replay_runs_started_at ON replay_runs (started_at DESC, id DESC);
