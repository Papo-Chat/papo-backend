-- +goose Up
-- Existing previews stay usable until their ordinary cache refresh.
ALTER TABLE embeds
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'generic',
    ADD COLUMN details JSONB;

-- Picture IDs are per fetch. A stale viewer must not silently show a replacement
-- image after an edit or a cache refresh.
CREATE TABLE embed_pictures (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    embed_id UUID NOT NULL REFERENCES embeds(id) ON DELETE CASCADE,
    position SMALLINT NOT NULL CHECK (position BETWEEN 0 AND 7),
    media_sha_hash TEXT NOT NULL REFERENCES media(sha_hash),
    width INTEGER CHECK (width > 0),
    height INTEGER CHECK (height > 0),
    alt_text TEXT NOT NULL DEFAULT '',
    UNIQUE (embed_id, position)
);
CREATE INDEX embed_pictures_media_idx ON embed_pictures(media_sha_hash);

-- +goose Down
DROP TABLE embed_pictures;
ALTER TABLE embeds DROP COLUMN details, DROP COLUMN kind;
