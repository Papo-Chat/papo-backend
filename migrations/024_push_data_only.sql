-- +goose Up
-- Só os dispositivos que pedem a entrega de dados cuidam da notificação.
ALTER TABLE push_devices ADD COLUMN data_only BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE push_devices DROP COLUMN data_only;
