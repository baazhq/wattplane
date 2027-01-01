-- Inventory schema, version 10: the site's token.
--
-- Every node agent sends the token with each call; the inventory manager
-- takes a call whose token's SHA-256 is here. The console makes the token
-- from a key of its own and the nonce, so the token itself is not kept.
--
-- There is one site, so one row. A console with several sites would key
-- this table by site.
CREATE TABLE site_tokens (
    id         smallint    PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    nonce      text        NOT NULL CHECK (nonce <> ''),
    token_hash bytea       NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_at timestamptz NOT NULL
);
