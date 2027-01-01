-- Inventory schema, version 16: the reading of a meter at a site on a
-- grid connection.

ALTER TABLE supply_readings
    -- What the meter measured: the load that shares the connection with
    -- compute, summed over the meters. Set on a meter's reading and only
    -- there; NULL on an inverter's reading and on a failed read. On a
    -- meter's reading available_now_mw is connection_limit_mw less this,
    -- never below zero, and the solar and battery columns are zero.
    ADD COLUMN other_load_mw       bigint,
    -- The connection's ceiling when the reading was taken: the most
    -- compute and the other load may draw together (site.connection_limit).
    -- NULL on an inverter's reading, and on a meter's reading taken with
    -- no limit stored. budget_rule takes one more word with it:
    -- connection_limit_missing, on a meter's reading with no limit stored.
    ADD COLUMN connection_limit_mw bigint CHECK (connection_limit_mw > 0),
    ADD CHECK (connection_limit_mw IS NULL OR other_load_mw IS NOT NULL);
