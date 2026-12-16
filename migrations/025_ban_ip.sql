-- +goose Up
-- Os banimentos anteriores também bloqueiam o último IP da conta.
ALTER TABLE users ADD COLUMN ban_ip BOOLEAN NOT NULL DEFAULT TRUE;

-- +goose Down
ALTER TABLE users DROP COLUMN ban_ip;
