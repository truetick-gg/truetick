-- +goose Up
-- Extra ports per server (extra-ports feature): Geyser/voice UDP, raw web-map TCP.
-- The HOST port is derived (provision.ExtraHostPort), never stored — only the
-- user's intent (proto + container port + label) lives here. slot 0..max-1 selects
-- the band. CASCADE drops ports when the server is deleted.
CREATE TABLE server_ports (
    server_id      TEXT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    slot           INT  NOT NULL,
    proto          TEXT NOT NULL CHECK (proto IN ('tcp','udp')),
    container_port INT  NOT NULL CHECK (container_port BETWEEN 1 AND 65535),
    label          TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (server_id, slot)
);

-- +goose Down
DROP TABLE server_ports;
