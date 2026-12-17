// Persistence of optional link metadata and ordered, access-controlled pictures.
package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"

	"papo/internal/models"
)

type cardDetails struct{ value *models.EmbedDetails }

func (d cardDetails) Value() (driver.Value, error) {
	if d.value == nil {
		return nil, nil
	}
	return json.Marshal(d.value)
}

func (d *cardDetails) Scan(src any) error {
	if src == nil {
		d.value = nil
		return nil
	}
	data, ok := src.([]byte)
	if !ok {
		return fmt.Errorf("unexpected embed metadata type %T", src)
	}
	return json.Unmarshal(data, &d.value)
}

func hasGallery(kind string) bool {
	return kind == models.CardPost || kind == models.CardCommunity
}

func replaceEmbedPictures(ctx context.Context, tx *sql.Tx, id string, input []models.EmbedPicture) ([]models.EmbedPicture, error) {
	if _, err := tx.ExecContext(ctx, "DELETE FROM embed_pictures WHERE embed_id = $1", id); err != nil {
		return nil, fmt.Errorf("replace embed pictures: %w", err)
	}
	var pictures []models.EmbedPicture
	for position, picture := range input {
		err := tx.QueryRowContext(ctx, `INSERT INTO embed_pictures
			(embed_id, position, media_sha_hash, width, height, alt_text)
			VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
			id, position, picture.MediaSHA, picture.Width, picture.Height, picture.AltText).Scan(&picture.ID)
		if err != nil {
			return nil, fmt.Errorf("insert embed picture: %w", err)
		}
		pictures = append(pictures, picture)
	}
	return pictures, nil
}

func listEmbedPictures(ctx context.Context, ids []string) (map[string][]models.EmbedPicture, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := GetDB().QueryContext(ctx, `SELECT p.embed_id, p.id, p.media_sha_hash, p.width, p.height, p.alt_text, m.mime_type
		FROM embed_pictures p JOIN media m ON m.sha_hash = p.media_sha_hash
		WHERE p.embed_id = ANY($1) ORDER BY p.embed_id,p.position`, ids)
	if err != nil {
		return nil, fmt.Errorf("list embed pictures: %w", err)
	}
	defer rows.Close()
	result := make(map[string][]models.EmbedPicture)
	for rows.Next() {
		var id string
		var picture models.EmbedPicture
		if err := rows.Scan(&id, &picture.ID, &picture.MediaSHA, &picture.Width, &picture.Height, &picture.AltText, &picture.MimeType); err != nil {
			return nil, fmt.Errorf("scan embed picture: %w", err)
		}
		result[id] = append(result[id], picture)
	}
	return result, rows.Err()
}
