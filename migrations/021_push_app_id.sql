-- +goose Up
-- app_id: o app que gerou o token do dispositivo, no provider. No FCM é o ID do
-- projeto Firebase com que o app foi compilado: o token só aceita push das
-- credenciais desse projeto, então o papo-push entrega cada dispositivo pela
-- credencial do app dele. Os registros anteriores não dizem de que app são e
-- são apagados; os apps registram o aparelho de novo.
DELETE FROM push_devices;
ALTER TABLE push_devices ADD COLUMN app_id TEXT NOT NULL;

-- push_apps: os apps (provider + app_id) a que o papo-push consegue entregar.
-- O papo-push grava a lista ao iniciar, a partir das credenciais e relays
-- configurados; o backend só aceita registrar dispositivos desses apps.
CREATE TABLE IF NOT EXISTS push_apps (
    provider TEXT NOT NULL,
    app_id TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (provider, app_id)
);

-- +goose Down
DROP TABLE IF EXISTS push_apps;
ALTER TABLE push_devices DROP COLUMN IF EXISTS app_id;
