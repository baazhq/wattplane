-- Inventory schema, version 4: node power read from the BMC.

-- base_power_mw is no longer only a fixed value from the agent's
-- configuration: an agent that reads its server's BMC sends a fresh value
-- with its reports.
ALTER TABLE nodes
    -- Where base_power_mw is from: 0 not said, 1 static (the agent's
    -- configuration), 2 bmc (worked out from a reading of the server's BMC).
    ADD COLUMN base_power_source  smallint NOT NULL DEFAULT 0 CHECK (base_power_source BETWEEN 0 AND 2),
    -- The power of the whole server as its BMC last reported it. NULL if the
    -- agent reads no BMC or has no reading yet.
    ADD COLUMN total_power_mw     bigint CHECK (total_power_mw >= 0),
    -- When the agent took that reading. NULL when there is none.
    ADD COLUMN base_power_read_at timestamptz,

    ADD CHECK ((total_power_mw IS NULL) = (base_power_read_at IS NULL));
