package models

import "time"

// PushDevice representa a tabela push_devices: um dispositivo registrado para
// notificação push (FCM), associado ao usuário autenticado que o registrou.
type PushDevice struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	Token      string    `json:"token"`
	Platform   string    `json:"platform"`
	Provider   string    `json:"provider"`
	AppID      string    `json:"app_id"`
	DeviceName *string   `json:"device_name"`
	DataOnly   bool      `json:"data_only"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// PushJobPayload é o payload gravado em push_outbox.payload (JSONB).
// Contém apenas o mínimo necessário para o papo-push construir a mensagem
// de push (título, corpo e IDs para o app abrir a conversa).
//
// AuthorID, WebhookID e AuthorAvatarURL identificam quem escreveu, para o app
// mostrar a imagem do autor sem abrir a conta: AuthorID numa mensagem de
// usuário; WebhookID e o avatar_url do autor externo (quando há) numa
// mensagem de webhook. São tirados da própria mensagem, então valem para
// qualquer webhook. Nunca levam o conteúdo da imagem.
type PushJobPayload struct {
	Type            string  `json:"type"`
	NotificationID  *string `json:"notification_id,omitempty"`
	MessageID       string  `json:"message_id"`
	ChannelID       string  `json:"channel_id"`
	Author          string  `json:"author"`
	Preview         string  `json:"preview"`
	AuthorID        string  `json:"author_id,omitempty"`
	WebhookID       string  `json:"webhook_id,omitempty"`
	AuthorAvatarURL string  `json:"author_avatar_url,omitempty"`

	// Contexto de exibição, preenchido só com PUBLIC_URL definida, para o app
	// montar a notificação completa sem abrir a conta: o endereço público do
	// servidor, os nomes do servidor, do canal (omitido em conversa direta) e
	// de quem escreveu, já cortados, e a URL pública completa da imagem do
	// autor. O papo-push só os manda nos modos full e generic.
	ServerURL             string `json:"server_url,omitempty"`
	ServerName            string `json:"server_name,omitempty"`
	ChannelType           string `json:"channel_type,omitempty"`
	ChannelName           string `json:"channel_name,omitempty"`
	AuthorName            string `json:"author_name,omitempty"`
	AuthorAvatarPublicURL string `json:"author_avatar_public_url,omitempty"`
}
