-- Inventory schema, version 9: days of sun a person brought.
--
-- Each row is a trace file, kept whole: the console turns a CSV a person
-- uploads into one, and sends its content to the simulator to replay it.
CREATE TABLE saved_traces (
    id       bigserial   PRIMARY KEY,
    -- The name it is shown by.
    name     text        NOT NULL CHECK (name <> ''),
    content  text        NOT NULL CHECK (content <> ''),
    saved_at timestamptz NOT NULL
);
