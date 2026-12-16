package models

import "time"

// UserChannelState representa a tabela user_channel_state.
type UserChannelState struct {
	UserID            string    `db:"user_id" json:"user_id"`
	ChannelID         string    `db:"channel_id" json:"channel_id"`
	LastReadMessageID string    `db:"last_read_message_id" json:"last_read_message_id"`
	LastReadAt        time.Time `db:"last_read_at" json:"last_read_at"`
}

// ReadState identifica a posição da leitura mesmo quando o cliente não tem
// a mensagem em cache. A ordem é (message_created_at, message_id).
type ReadState struct {
	ChannelID        string    `json:"channel_id"`
	MessageID        string    `json:"message_id"`
	MessageCreatedAt time.Time `json:"message_created_at"`
	LastReadAt       time.Time `json:"last_read_at"`
}

// ChannelRead identifica até qual mensagem o usuário leu um canal.
type ChannelRead struct {
	ChannelID string `json:"channel_id"`
	MessageID string `json:"message_id"`
}
