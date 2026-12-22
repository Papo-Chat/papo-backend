-- +goose Up
-- Site icons use the same authenticated picture relay, outside the gallery.
ALTER TABLE embed_pictures DROP CONSTRAINT embed_pictures_position_check,
    ADD CONSTRAINT embed_pictures_position_check CHECK (position BETWEEN -1 AND 7);

-- +goose Down
DELETE FROM embed_pictures WHERE position = -1;
ALTER TABLE embed_pictures DROP CONSTRAINT embed_pictures_position_check,
    ADD CONSTRAINT embed_pictures_position_check CHECK (position BETWEEN 0 AND 7);
