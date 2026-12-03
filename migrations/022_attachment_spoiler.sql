-- +goose Up
-- spoiler: o remetente marcou o attachment como spoiler no envio da mensagem
-- (campo spoiler_attachments de POST /messages e do envio por webhook). Os
-- clientes escondem a mídia até a pessoa pedir para ver. Definido só no
-- envio; a edição da mensagem não muda. Os attachments já existentes ficam
-- sem spoiler.
ALTER TABLE attachments
    ADD COLUMN spoiler BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE attachments DROP COLUMN IF EXISTS spoiler;
