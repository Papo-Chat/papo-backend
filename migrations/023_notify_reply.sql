-- +goose Up
-- Antes de notify_reply, toda resposta notificava o autor da mensagem
-- referenciada. O padrão preserva esse comportamento no histórico.
ALTER TABLE messages
    ADD COLUMN notify_reply BOOLEAN NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE messages DROP COLUMN IF EXISTS notify_reply;
