// Package models contém os tipos de payload do papo-push (dupla do
// backend/internal/models para o módulo próprio).
package models

// PushJobPayload é o payload gravado em push_outbox.payload (JSONB).
// Contém apenas o mínimo necessário para o papo-push construir a mensagem
// de push (título, corpo e IDs para o app abrir a conversa).
type PushJobPayload struct {
	Type           string  `json:"type"`
	NotificationID *string `json:"notification_id,omitempty"`
	MessageID      string  `json:"message_id"`
	ChannelID      string  `json:"channel_id"`
	Author         string  `json:"author"`
	Preview        string  `json:"preview"`
	// Quem escreveu, para o app buscar a imagem pública do autor: o usuário,
	// ou o webhook e o avatar_url do autor externo. Vazios em jobs antigos.
	AuthorID        string `json:"author_id,omitempty"`
	WebhookID       string `json:"webhook_id,omitempty"`
	AuthorAvatarURL string `json:"author_avatar_url,omitempty"`
	// Contexto de exibição (backend com PUBLIC_URL): endereço público do
	// servidor, nomes do servidor, do canal e de quem escreveu, e a URL
	// pública completa da imagem do autor. Vazios em jobs antigos.
	ServerURL             string `json:"server_url,omitempty"`
	ServerName            string `json:"server_name,omitempty"`
	ChannelType           string `json:"channel_type,omitempty"`
	ChannelName           string `json:"channel_name,omitempty"`
	AuthorName            string `json:"author_name,omitempty"`
	AuthorAvatarPublicURL string `json:"author_avatar_public_url,omitempty"`
}
