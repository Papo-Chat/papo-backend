package models

import "time"

// Message representa a tabela messages.
// ReplyTo referencia a mensagem respondida (sempre do mesmo canal). Não há FK:
// a mensagem referenciada pode ser excluída e o valor permanece como
// apontador pendente (o frontend exibe "mensagem não disponível").
type Message struct {
	ID        string     `db:"id" json:"id"`
	ChannelID string     `db:"channel_id" json:"channel_id"`
	AuthorID  *string    `db:"author_id" json:"author_id"`
	Content   *string    `db:"content" json:"content"`
	CreatedAt time.Time  `db:"created_at" json:"created_at"`
	EditedAt  *time.Time `db:"edited_at" json:"edited_at"`
	ReplyTo   *string    `db:"reply_to" json:"reply_to"`
	// NotifyReply controla apenas a notificação ao autor de ReplyTo.
	NotifyReply bool `db:"notify_reply" json:"notify_reply"`
	// WebhookID/ExternalAuthor identificam mensagens de webhook (NULL em
	// mensagens humanas). ExternalMessageID é a chave de idempotência do
	// envio e jamais é serializada para clientes.
	WebhookID         *string         `db:"webhook_id" json:"webhook_id,omitempty"`
	ExternalAuthor    *ExternalAuthor `json:"external_author,omitempty"`
	ExternalMessageID *string         `json:"-"`
}

// PinnedMessage representa a tabela pinned_messages: uma mensagem fixada em um
// canal. A PK (channel_id, message_id) torna a fixação idempotente.
type PinnedMessage struct {
	ChannelID string    `db:"channel_id" json:"channel_id"`
	MessageID string    `db:"message_id" json:"message_id"`
	PinnedBy  *string   `db:"pinned_by" json:"pinned_by"`
	PinnedAt  time.Time `db:"pinned_at" json:"pinned_at"`
}

// MessageAttachment é a informação mínima do attachment exposta nas respostas
// de mensagens (listagem, criação e edição). ModerationStatus é o estado da
// moderação assíncrona de imagens (nudez/gore): pending/processing/
// clean/sensitive/blocked/failed (ver migrations/008_moderation.sql).
// Width/Height são as dimensões do vídeo original extraídas do contêiner,
// quando suportado e considerado seguro; caso contrário são null.
// ThumbnailWidth/ThumbnailHeight são a geometria da thumbnail gerada no upload
// (tabela attachment_thumbnails): o frontend reserva o box da imagem antes do
// download, evitando o salto de layout quando a mídia entra no viewport.
// Ambos são null quando não há thumbnail (ou quando o registro não tem
// dimensões válidas).
// Spoiler indica que o remetente marcou o attachment como spoiler no envio
// (campo spoiler_attachments): o cliente esconde a mídia até a pessoa pedir
// para ver. Sempre presente; a edição da mensagem não o muda.
type MessageAttachment struct {
	ID               string    `json:"id"`
	MimeType         string    `json:"mime_type"`
	OriginalFileName string    `json:"original_file_name"`
	SizeBytes        int64     `json:"size_bytes"`
	Width            *int      `json:"width"`
	Height           *int      `json:"height"`
	ThumbnailID      *string   `json:"thumbnail_id"`
	ThumbnailWidth   *int      `json:"thumbnail_width"`
	ThumbnailHeight  *int      `json:"thumbnail_height"`
	CreatedAt        time.Time `json:"created_at"`
	ModerationStatus string    `json:"moderation_status"`
	Spoiler          bool      `json:"spoiler"`
}

// MessageWithAttachment é a mensagem com seus attachments, embeds e contagem
// de reações, como exposta pela API (respostas de listagem, criação e edição
// de mensagens). UserReactions são as reações do usuário autenticado à
// mensagem (vazio quando ele não reagiu).
type MessageWithAttachment struct {
	Message
	Attachments   []MessageAttachment      `json:"attachments"`
	Embeds        []Embed                  `json:"embeds"`
	Reactions     []MessageReactionSummary `json:"reactions"`
	UserReactions []MessageUserReaction    `json:"user_reactions"`
}

// MessageList é a resposta de GET /channels/:channel_id/messages.
type MessageList struct {
	ChannelID string                  `json:"channel_id"`
	Messages  []MessageWithAttachment `json:"messages"`
	HasMore   bool                    `json:"has_more"`
}

// PinnedMessageList é a resposta de GET /channels/:channel_id/pinned: as
// mensagens pinadas do canal, na ordem em que foram fixadas (pinned_at).
// Pinned é [] (nunca null) quando o canal não tem mensagens pinadas.
type PinnedMessageList struct {
	ChannelID string                  `json:"channel_id"`
	Pinned    []MessageWithAttachment `json:"pinned"`
}
