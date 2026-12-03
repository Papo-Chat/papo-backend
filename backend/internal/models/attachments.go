package models

import "time"

// Upload representa a tabela attachments.
// MediaShaHash referencia o blob do arquivo na tabela media; MimeType e
// SizeBytes vêm da tabela media (join) e FilePath é resolvido do hash pelo
// service (caminho do blob em disco).
// Spoiler é a marcação de spoiler feita pelo remetente no envio da mensagem
// (migrations/022_attachment_spoiler.sql), exposta nas respostas de mensagens
// via MessageAttachment.Spoiler.
type Attachments struct {
	ID               string    `db:"id" json:"id"`
	OriginalFileName string    `db:"original_file_name" json:"original_file_name"`
	MediaShaHash     string    `db:"media_sha_hash" json:"-"`
	MimeType         string    `json:"mime_type"`
	FilePath         string    `json:"-"`
	MessagesID       *string   `db:"messages_id" json:"-"`
	SizeBytes        int64     `json:"size_bytes"`
	Width            *int      `db:"width" json:"-"`
	Height           *int      `db:"height" json:"-"`
	Spoiler          bool      `db:"spoiler" json:"-"`
	CreatedBy        *string   `db:"created_by" json:"-"`
	CreatedAt        time.Time `db:"created_at" json:"created_at"`

	// Moderação de imagens (nudez/gore), assíncrona. ModerationStatus:
	// pending/processing/clean/sensitive/blocked/failed (ver
	// migrations/008_moderation.sql). Exposto nas respostas de mensagens via
	// MessageAttachment.ModerationStatus.
	ModerationStatus       string     `db:"moderation_status" json:"-"`
	ModerationAttempts     int        `db:"moderation_attempts" json:"-"`
	ModerationCheckedAt    *time.Time `db:"moderation_checked_at" json:"-"`
	ModerationUpdatedAt    *time.Time `db:"moderation_updated_at" json:"-"`
	ModerationModelVersion *string    `db:"moderation_model_version" json:"-"`
	ModerationSFWScore     *float64   `db:"moderation_sfw_score" json:"-"`
	ModerationNudityScore  *float64   `db:"moderation_nudity_score" json:"-"`
	ModerationGoreScore    *float64   `db:"moderation_gore_score" json:"-"`
}

// AttachmentThumbnail representa a tabela attachment_thumbnails.
// Kind: 'preview' (512px / 128px GIF).
// MediaShaHash referencia o blob da thumbnail na tabela media; MimeType vem
// da tabela media (join) e FilePath é resolvido do hash pelo service.
type AttachmentThumbnail struct {
	ID           string    `db:"id" json:"id"`
	AttachmentID string    `db:"attachment_id" json:"attachment_id"`
	Kind         string    `db:"kind" json:"kind"`
	MediaShaHash string    `db:"media_sha_hash" json:"-"`
	MimeType     string    `json:"mime_type"`
	FilePath     string    `json:"-"`
	Width        int       `db:"width" json:"width"`
	Height       int       `db:"height" json:"height"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
}
