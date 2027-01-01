-- Inventory schema, version 1.
--
-- Units: power in milliwatts (mW), energy in millijoules (mJ), matching NVML.
-- Battery power is positive when discharging. All times are timestamptz.
--
-- Only the inventory manager connects to this database.

-- One row per GPU node, identified by its cluster and its name: a site may
-- run more than one cluster, and a node name is unique only within one.
-- Written by RegisterNode; last_seen_at by every ReportSamples. A node is
-- "stale" when last_seen_at is older than the inventory manager's stale
-- window; that is computed on read, not stored.
CREATE TABLE nodes (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster        text        NOT NULL CHECK (cluster <> ''),
    name           text        NOT NULL CHECK (name <> ''),
    labels         jsonb       NOT NULL DEFAULT '{}',
    kernel_version text        NOT NULL DEFAULT '',
    driver_version text        NOT NULL DEFAULT '',
    agent_version  text        NOT NULL DEFAULT '',
    -- Everything on the node that is not a GPU.
    base_power_mw  bigint      NOT NULL DEFAULT 0 CHECK (base_power_mw >= 0),
    registered_at  timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz NOT NULL DEFAULT now(),

    UNIQUE (cluster, name)
);

-- One row per physical GPU, keyed by its NVML UUID.
--   discovered columns: written by RegisterNode
--   sample columns:     overwritten by every ReportSamples (latest only)
--   desired columns:    written by RecordDecisions
CREATE TABLE gpus (
    uuid                 text        PRIMARY KEY,
    node_id              bigint      NOT NULL REFERENCES nodes (id),
    gpu_index            integer     NOT NULL CHECK (gpu_index >= 0),

    -- Discovered.
    model                text        NOT NULL,
    pci_bus_id           text        NOT NULL DEFAULT '',
    memory_bytes         bigint      NOT NULL DEFAULT 0 CHECK (memory_bytes >= 0),
    min_limit_mw         bigint      NOT NULL CHECK (min_limit_mw >= 0),
    max_limit_mw         bigint      NOT NULL,
    default_limit_mw     bigint      NOT NULL,
    -- 0 means "use min_limit_mw".
    safe_limit_mw        bigint      NOT NULL DEFAULT 0 CHECK (safe_limit_mw >= 0),
    slowdown_temp_c      integer     NOT NULL DEFAULT 0,
    first_seen_at        timestamptz NOT NULL DEFAULT now(),
    -- Set when the node registers without this GPU; cleared if it returns.
    removed_at           timestamptz,

    -- Latest sample. NULL until the node reports one.
    sampled_at           timestamptz,
    power_draw_mw        bigint,
    enforced_limit_mw    bigint,
    gpu_temp_c           integer,
    mem_temp_c           integer,
    utilization_pct      double precision,
    energy_mj            numeric(20, 0),

    -- The limit the site controller last decided. NULL until it decides one.
    desired_limit_mw     bigint,
    desired_limit_set_at timestamptz,

    CHECK (max_limit_mw >= min_limit_mw),
    CHECK ((desired_limit_mw IS NULL) = (desired_limit_set_at IS NULL))
);

CREATE INDEX gpus_node_id_idx ON gpus (node_id);

-- One row per tick of the site controller's loop: what the site could supply,
-- summed over its inverters. A tick whose read failed has error set and no
-- numbers.
CREATE TABLE supply_readings (
    id               bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    read_at          timestamptz NOT NULL,
    recorded_at      timestamptz NOT NULL DEFAULT now(),
    error            text,
    available_now_mw bigint,
    pv_mw            bigint,
    battery_mw       bigint,
    load_mw          bigint,
    rated_ac_mw      bigint,
    max_discharge_mw bigint,
    min_soc_pct      double precision,
    max_reserve_pct  double precision,

    CHECK (error IS NULL OR error <> ''),
    CHECK (
        (error IS NULL AND num_nulls(available_now_mw, pv_mw, battery_mw, load_mw,
            rated_ac_mw, max_discharge_mw, min_soc_pct, max_reserve_pct) = 0)
        OR
        (error IS NOT NULL AND num_nonnulls(available_now_mw, pv_mw, battery_mw, load_mw,
            rated_ac_mw, max_discharge_mw, min_soc_pct, max_reserve_pct) = 0)
    )
);

CREATE INDEX supply_readings_read_at_idx ON supply_readings (read_at DESC, id DESC);

-- Each inverter's share of one supply reading.
CREATE TABLE inverter_readings (
    supply_reading_id bigint           NOT NULL REFERENCES supply_readings (id) ON DELETE CASCADE,
    -- Order of the inverter in the controller's configuration, from 0.
    position          integer          NOT NULL CHECK (position >= 0),
    -- The address the controller reads it at, such as "host:502".
    inverter          text             NOT NULL,
    read_at           timestamptz      NOT NULL,
    -- 0 unknown, 1 off, 2 empty, 3 discharging, 4 charging, 5 full,
    -- 6 holding, 7 testing.
    battery_state     smallint         NOT NULL DEFAULT 0 CHECK (battery_state BETWEEN 0 AND 7),
    pv_mw             bigint           NOT NULL,
    battery_mw        bigint           NOT NULL,
    load_mw           bigint           NOT NULL,
    soc_pct           double precision NOT NULL,
    reserve_pct       double precision NOT NULL,
    rated_ac_mw       bigint           NOT NULL,
    capacity_wh       double precision NOT NULL,
    max_charge_mw     bigint           NOT NULL,
    max_discharge_mw  bigint           NOT NULL,

    PRIMARY KEY (supply_reading_id, position)
);

-- One row per change of one GPU's power limit: the audit record. Rows are
-- only ever inserted.
CREATE TABLE decisions (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    decided_at        timestamptz NOT NULL,
    recorded_at       timestamptz NOT NULL DEFAULT now(),
    gpu_uuid          text        NOT NULL REFERENCES gpus (uuid),
    -- Copied, so the record still reads correctly if the GPU moves nodes.
    cluster           text        NOT NULL,
    node_name         text        NOT NULL,
    old_limit_mw      bigint      NOT NULL,
    new_limit_mw      bigint      NOT NULL CHECK (new_limit_mw >= 0),
    -- A short stable word, such as supply_follow or supply_stale.
    reason            text        NOT NULL CHECK (reason <> ''),
    -- The site power the decision was computed from, after the margin.
    available_site_mw bigint      NOT NULL,
    -- True when it was a fallback because supply readings stopped.
    stale             boolean     NOT NULL DEFAULT false,
    -- The reading that caused it. NULL if there was none.
    supply_reading_id bigint      REFERENCES supply_readings (id) ON DELETE SET NULL
);

CREATE INDEX decisions_decided_at_idx ON decisions (decided_at DESC, id DESC);
CREATE INDEX decisions_gpu_uuid_idx ON decisions (gpu_uuid, decided_at DESC, id DESC);
CREATE INDEX decisions_supply_reading_id_idx ON decisions (supply_reading_id);

-- A single row: when the site controller last completed a tick. Agents'
-- limits stay valid only while this keeps moving.
CREATE TABLE control_state (
    id                 boolean     PRIMARY KEY DEFAULT true CHECK (id),
    controller_seen_at timestamptz
);

INSERT INTO control_state (id) VALUES (true);
