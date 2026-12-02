-- +goose Up
CREATE TABLE accounts (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO accounts (id, name) VALUES ('default', 'Default account');

ALTER TABLE servers ADD COLUMN account_id TEXT NOT NULL DEFAULT 'default' REFERENCES accounts(id);
ALTER TABLE servers ADD COLUMN ram_mb     INT  NOT NULL DEFAULT 4096;

CREATE TABLE wallets (
    account_id     TEXT PRIMARY KEY REFERENCES accounts(id),
    balance_micros BIGINT NOT NULL DEFAULT 0,
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO wallets (account_id, balance_micros) VALUES ('default', 0);

CREATE TABLE ledger (
    id            BIGSERIAL PRIMARY KEY,
    account_id    TEXT NOT NULL REFERENCES accounts(id),
    ts            TIMESTAMPTZ NOT NULL DEFAULT now(),
    amount_micros BIGINT NOT NULL,
    kind          TEXT NOT NULL,
    server_id     TEXT,
    note          TEXT
);

-- +goose Down
DROP TABLE ledger;
DROP TABLE wallets;
ALTER TABLE servers DROP COLUMN ram_mb;
ALTER TABLE servers DROP COLUMN account_id;
DROP TABLE accounts;
