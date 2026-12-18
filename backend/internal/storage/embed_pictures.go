// Persistence of optional link metadata and ordered, access-controlled pictures.
package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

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

// GetReadableEmbedPicture checks membership and visibility in one statement.
// Never fetch the rest of the gallery or any private blob by hash alone.
func GetReadableEmbedPicture(ctx context.Context, userID, embedID, pictureID string) (models.EmbedPicture, error) {
	var picture models.EmbedPicture
	err := GetDB().QueryRowContext(ctx, `SELECT p.media_sha_hash, m.mime_type
		FROM embed_pictures p JOIN media m ON m.sha_hash = p.media_sha_hash
		WHERE p.embed_id = $2 AND p.id = $3 AND `+readableEmbed, userID, embedID, pictureID).
		Scan(&picture.MediaSHA, &picture.MimeType)
	if err != nil {
		return models.EmbedPicture{}, mapStorageError(err)
	}
	return picture, nil
}

func samePictures(a, b []models.EmbedPicture) bool {
	return slices.EqualFunc(a, b, func(x, y models.EmbedPicture) bool {
		return x.MediaSHA == y.MediaSHA && x.AltText == y.AltText
	})
}

type embedImages struct {
	gallery []models.EmbedPicture
	icon    *models.EmbedPicture
}

func sameIcon(a, b *models.EmbedPicture) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.MediaSHA == b.MediaSHA
}

// The parent upsert serializes refreshes. Keep identities by content, even
// after reordering, and leave unchanged galleries untouched.
func replaceEmbedPictures(ctx context.Context, tx *sql.Tx, id string, input []models.EmbedPicture) ([]models.EmbedPicture, error) {
	if len(input) == 0 {
		_, err := tx.ExecContext(ctx, "DELETE FROM embed_pictures WHERE embed_id = $1 AND position >= 0", id)
		return nil, err
	}
	current, err := listEmbedPictures(ctx, tx, []string{id})
	if err != nil {
		return nil, err
	}
	old := current[id].gallery
	if samePictures(old, input) {
		return old, nil
	}

	ids := make(map[string]string, len(old))
	for _, p := range old {
		ids[p.MediaSHA] = p.ID
	}
	if len(old) > 0 {
		if _, err := tx.ExecContext(ctx, "DELETE FROM embed_pictures WHERE embed_id = $1 AND position >= 0", id); err != nil {
			return nil, err
		}
	}
	pictures := slices.Clone(input)
	for i, p := range pictures {
		p.ID = ids[p.MediaSHA]
		if p.ID == "" {
			p.ID = uuid.NewString()
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO embed_pictures
			(id, embed_id, position, media_sha_hash, width, height, alt_text)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			p.ID, id, i, p.MediaSHA, p.Width, p.Height, p.AltText)
		if err != nil {
			return nil, fmt.Errorf("insert embed picture: %w", err)
		}
		pictures[i] = p
	}
	return pictures, nil
}

// Position -1 keeps the icon independent of gallery order and capacity.
// A changed icon gets a new relay URL even if it also appears in the gallery.
func replaceSiteIcon(ctx context.Context, tx *sql.Tx, id string, icon *models.EmbedPicture) (*models.EmbedPicture, error) {
	if icon == nil {
		_, err := tx.ExecContext(ctx, "DELETE FROM embed_pictures WHERE embed_id = $1 AND position = -1", id)
		return nil, err
	}
	stored := *icon
	err := tx.QueryRowContext(ctx, `INSERT INTO embed_pictures
        (embed_id, position, media_sha_hash, width, height) VALUES ($1,-1,$2,$3,$4)
        ON CONFLICT (embed_id,position) DO UPDATE SET
            id = CASE WHEN embed_pictures.media_sha_hash = EXCLUDED.media_sha_hash
                      THEN embed_pictures.id ELSE EXCLUDED.id END,
            media_sha_hash = EXCLUDED.media_sha_hash, width = EXCLUDED.width, height = EXCLUDED.height
        RETURNING id`, id, icon.MediaSHA, icon.Width, icon.Height).Scan(&stored.ID)
	if err != nil {
		return nil, fmt.Errorf("replace embed icon: %w", err)
	}
	return &stored, nil
}

type embedQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func listEmbedPictures(ctx context.Context, db embedQuery, ids []string) (map[string]embedImages, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT p.embed_id, p.position, p.id, p.media_sha_hash, p.width, p.height, p.alt_text, m.mime_type
		FROM embed_pictures p JOIN media m ON m.sha_hash = p.media_sha_hash
		WHERE p.embed_id = ANY($1) ORDER BY p.embed_id,p.position`, ids)
	if err != nil {
		return nil, fmt.Errorf("list embed pictures: %w", err)
	}
	defer rows.Close()
	result := make(map[string]embedImages)
	for rows.Next() {
		var id string
		var picture models.EmbedPicture
		var position int
		if err := rows.Scan(&id, &position, &picture.ID, &picture.MediaSHA, &picture.Width, &picture.Height, &picture.AltText, &picture.MimeType); err != nil {
			return nil, fmt.Errorf("scan embed picture: %w", err)
		}
		images := result[id]
		if position == -1 {
			images.icon = &picture
		} else {
			images.gallery = append(images.gallery, picture)
		}
		result[id] = images
	}
	return result, rows.Err()
}
