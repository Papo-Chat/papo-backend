package websocket

import (
	"time"

	"papo/internal/models"
	"papo/internal/webrtc"
)

// EventType identifica o tipo de um evento WebSocket.
type EventType string

const (
	EventTypeMessage             EventType = "message"
	EventTypeMessageEdit         EventType = "message_edit"
	EventTypeMessageDelete       EventType = "message_delete"
	EventTypeMessagePin          EventType = "message_pin"
	EventTypeChannelCreate       EventType = "channel_create"
	EventTypeChannelUpdate       EventType = "channel_update"
	EventTypeChannelDelete       EventType = "channel_delete"
	EventTypeTyping              EventType = "typing"
	EventTypeAvatarUpdate        EventType = "avatar_update"
	EventTypePresenceUpdate      EventType = "presence_update"
	EventTypePresenceSync        EventType = "presence_sync"
	EventTypePresenceActivity    EventType = "presence_activity"
	EventTypeHeartbeat           EventType = "heartbeat"
	EventTypeHeartbeatAck        EventType = "heartbeat_ack"
	EventTypeError               EventType = "error"
	EventTypeMessageEmbedsUpdate EventType = "message_embeds_update"
	EventTypeUserJoin            EventType = "user_join"
	EventTypeReactUpdate         EventType = "react_update"
	EventTypeNewNotification     EventType = "new_notification"
	EventTypeReadState           EventType = "read_state"
	EventTypeRoleAdd             EventType = "role_add"
	EventTypeRoleRemove          EventType = "role_remove"
	EventTypeRoleUpdate          EventType = "role_update"
	EventTypeRoleDelete          EventType = "role_delete"
	EventTypeDMUpdate            EventType = "dm_update"
	EventTypeUserSettingsUpdate  EventType = "user_settings_update"
	EventTypeEmojiCreated        EventType = "emoji_created"
	// Eventos de voz (canais type "voice" + SFU). Inbound: client → server.
	// Outbound: voice_joined, voice_answer, voice_ice_candidate,
	// voice_state_update, voice_leave, active_speaker_update, voice_audio_routes.
	EventTypeVoiceJoin         EventType = "voice_join"
	EventTypeVoiceLeave        EventType = "voice_leave"
	EventTypeVoiceOffer        EventType = "voice_offer"
	EventTypeVoiceAnswer       EventType = "voice_answer"
	EventTypeVoiceICECandidate EventType = "voice_ice_candidate"
	EventTypeTrackSubscribe    EventType = "track_subscribe"
	EventTypeTrackUnsubscribe  EventType = "track_unsubscribe"
	EventTypeVoiceMute         EventType = "voice_mute"
	EventTypeVoiceCamera       EventType = "voice_camera"
	EventTypeScreenShareStart  EventType = "screen_share_start"
	EventTypeScreenShareStop   EventType = "screen_share_stop"
	EventTypeVoiceAudioRoutes  EventType = "voice_audio_routes"
	// EventTypeAttachmentModerationUpdate é o evento de mudança de estado da
	// moderação assíncrona de um attachment de imagem (sensitive; o blocked
	// chega como message_delete, pois a mensagem inteira é excluída).
	EventTypeAttachmentModerationUpdate EventType = "attachment_moderation_update"
)

// IsInbound indica se o tipo de evento é aceito no sentido cliente ->
// servidor, conforme o contrato da API.
func (t EventType) IsInbound() bool {
	switch t {
	case EventTypeTyping, EventTypePresenceActivity, EventTypeHeartbeat,
		EventTypeVoiceJoin, EventTypeVoiceLeave, EventTypeVoiceOffer,
		EventTypeVoiceAnswer, EventTypeVoiceICECandidate,
		EventTypeTrackSubscribe, EventTypeTrackUnsubscribe,
		EventTypeVoiceMute, EventTypeVoiceCamera,
		EventTypeScreenShareStart, EventTypeScreenShareStop:
		return true
	default:
		return false
	}
}

// Eventos inbound (cliente -> servidor)

// TypingInbound é o evento de digitação enviado pelo cliente.
type TypingInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
}

// PresenceActivityInbound informa atividade real do usuário nessa conexão.
// Não é keepalive: o backend usa o intervalo entre esses eventos para o
// away automático efêmero.
type PresenceActivityInbound struct {
	Type EventType `json:"type"`
}

// HeartbeatInbound é o evento de keepalive enviado pelo cliente.
type HeartbeatInbound struct {
	Type EventType `json:"type"`
}

// Eventos inbound de voz (cliente -> servidor). O despachamento e a permissão
// (connect_voice no join; membership nos demais) ficam em voice.go.

// VoiceJoinInbound pede a entrada do usuário na sala de voz do canal.
type VoiceJoinInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	// Quantas faixas o cliente quer receber ao mesmo tempo (opcional).
	ReceiveSlots webrtc.ReceiveSlotsRequest `json:"receive_slots"`
}

// VoiceLeaveInbound pede a saída explícita do usuário da sala de voz.
type VoiceLeaveInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
}

// VoiceOfferInbound é a oferta SDP do cliente (join, screen share, mais slots).
type VoiceOfferInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	SDP       string    `json:"sdp"`
}

// VoiceAnswerInbound é a resposta SDP do cliente a uma renegociação do servidor.
type VoiceAnswerInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	SDP       string    `json:"sdp"`
}

// VoiceICECandidateInbound é um candidate trickle de ICE do cliente.
type VoiceICECandidateInbound struct {
	Type          EventType `json:"type"`
	ChannelID     string    `json:"channel_id"`
	Candidate     string    `json:"candidate"`
	SDPMid        *string   `json:"sdp_mid"`
	SDPMLineIndex *int      `json:"sdp_mline_index"`
}

// TrackSubscribeInbound pede o forward de uma track do publisher. Kind:
// video, screen ou screen_audio (áudio da transmissão, faixa separada do mic).
type TrackSubscribeInbound struct {
	Type        EventType `json:"type"`
	ChannelID   string    `json:"channel_id"`
	PublisherID string    `json:"publisher_id"`
	Kind        string    `json:"kind"`
}

// TrackUnsubscribeInbound para o forward da track (video/screen/screen_audio)
// do publisher.
type TrackUnsubscribeInbound struct {
	Type        EventType `json:"type"`
	ChannelID   string    `json:"channel_id"`
	PublisherID string    `json:"publisher_id"`
	Kind        string    `json:"kind"`
}

// VoiceMuteInbound atualiza o estado do mic do usuário.
type VoiceMuteInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	Muted     bool      `json:"muted"`
}

// VoiceCameraInbound atualiza o estado da câmera do usuário.
type VoiceCameraInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	On        bool      `json:"on"`
}

// ScreenShareStartInbound marca o início do screen share (a track chega na
// renegociação seguinte).
type ScreenShareStartInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
}

// ScreenShareStopInbound marca o fim do screen share.
type ScreenShareStopInbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
}

// Eventos outbound (servidor -> cliente)

// MessageOutbound é o evento de nova mensagem distribuído aos clientes.
// Attachments omite o campo quando a mensagem não tem attachments.
// ReplyTo é a mensagem referenciada (null quando a mensagem não é uma
// resposta); pode apontar para uma mensagem já excluída (apontador pendente).
type MessageOutbound struct {
	Type      EventType `json:"type"`
	ID        string    `json:"id"`
	ChannelID string    `json:"channel_id"`
	AuthorID  string    `json:"author_id"`
	// WebhookID/ExternalAuthor estão presentes somente em mensagens enviadas
	// por webhook (author_id vazio nesse caso).
	WebhookID      *string                    `json:"webhook_id,omitempty"`
	ExternalAuthor *models.ExternalAuthor     `json:"external_author,omitempty"`
	Content        string                     `json:"content"`
	CreatedAt      time.Time                  `json:"created_at"`
	ReplyTo        *string                    `json:"reply_to"`
	NotifyReply    bool                       `json:"notify_reply"`
	Attachments    []models.MessageAttachment `json:"attachments,omitempty"`
}

// MessageEditOutbound é o evento de edição de mensagem distribuído aos clientes.
type MessageEditOutbound struct {
	Type      EventType `json:"type"`
	ID        string    `json:"id"`
	ChannelID string    `json:"channel_id"`
	Content   string    `json:"content"`
	EditedAt  time.Time `json:"edited_at"`
}

// MessageDeleteOutbound é o evento de exclusão de mensagem distribuído aos clientes.
type MessageDeleteOutbound struct {
	Type      EventType `json:"type"`
	ID        string    `json:"id"`
	ChannelID string    `json:"channel_id"`
}

// AttachmentModerationUpdateOutbound é o evento de mudança de estado da
// moderação assíncrona de um attachment de imagem (nudez/gore), distribuído
// aos leitores do canal após a inferência. Status: sensitive (clean não
// gera evento; blocked exclui a mensagem e gera message_delete).
type AttachmentModerationUpdateOutbound struct {
	Type         EventType `json:"type"`
	ChannelID    string    `json:"channel_id"`
	MessageID    string    `json:"message_id"`
	AttachmentID string    `json:"attachment_id"`
	Status       string    `json:"status"`
}

// MessageEmbedsUpdateOutbound é o evento de embeds de uma mensagem: distribuído
// quando os embeds da mensagem mudam (embeds automáticos processados em
// background após criação/edição, substituição na edição, remoção ou refetch por
// expiração de cache). Um evento por mensagem, com a lista ATUAL de embeds dela
// — o cliente substitui o que tem em cache, sem diff.
//
// A lista contém apenas metadados: a mídia (imagem do embed, vídeo) é carregada
// sob demanda por GET /embeds/:embed_id e GET /embeds/:embed_id/video. Nenhuma
// imagem é transmitida em base64 no evento.
type MessageEmbedsUpdateOutbound struct {
	Type      EventType      `json:"type"`
	ChannelID string         `json:"channel_id"`
	MessageID string         `json:"message_id"`
	Embeds    []models.Embed `json:"embeds"`
}

// ReactUpdateOutbound é o evento de atualização de reação em uma mensagem
// (reação adicionada ou removida), distribuído aos clientes que leem o canal.
// EmojiID é o id do emoji custom do banco (null para emoji unicode) e
// Unicode é o emoji unicode (null para emoji custom). Count é o número de
// usuários que reagiram com aquele emoji após a operação (0 quando a última
// reação foi removida).
type ReactUpdateOutbound struct {
	Type      EventType `json:"type"`
	MessageID string    `json:"message_id"`
	EmojiID   *string   `json:"emoji_id"`
	Unicode   *string   `json:"unicode"`
	Count     int       `json:"count"`
}

// MessagePinOutbound é o evento de fixação de mensagem (pin adicionado ou
// removido), distribuído aos clientes que leem o canal. IsPinned é true
// quando a mensagem passou a estar pinada e false quando a fixação foi
// removida.
type MessagePinOutbound struct {
	Type      EventType `json:"type"`
	MessageID string    `json:"message_id"`
	IsPinned  bool      `json:"is_pinned"`
}

// ChannelCreateOutbound é o evento de criação de canal distribuído aos clientes.
// Topic é null para canais category (ou sem tópico).
// ParentID é a categoria do canal; null quando ele não está em uma categoria.
type ChannelCreateOutbound struct {
	Type        EventType `json:"type"`
	ChannelID   string    `json:"channel_id"`
	Name        string    `json:"name"`
	ChannelType string    `json:"channel_type"`
	Position    int       `json:"position"`
	Topic       *string   `json:"topic"`
	ParentID    *string   `json:"parent_id"`
}

// ChannelUpdateOutbound é o evento de atualização de canal distribuído aos clientes.
// Topic é null para canais category (ou sem tópico).
// ParentID é a categoria atual do canal (null: sem categoria). Vai em todo
// channel_update porque mover um canal de categoria pode não mudar nome nem
// posição: sem o campo, o cliente não veria a mudança.
type ChannelUpdateOutbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	Name      string    `json:"name"`
	Position  int       `json:"position"`
	Topic     *string   `json:"topic"`
	ParentID  *string   `json:"parent_id"`
}

// ChannelDeleteOutbound é o evento de exclusão de canal distribuído aos clientes.
type ChannelDeleteOutbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
}

// TypingOutbound é o evento de digitação distribuído aos clientes.
type TypingOutbound struct {
	Type      EventType `json:"type"`
	ChannelID string    `json:"channel_id"`
	UserID    string    `json:"user_id"`
	IsTyping  bool      `json:"is_typing"`
}

// AvatarUpdateOutbound é o evento de atualização de avatar distribuído aos
// clientes.
type AvatarUpdateOutbound struct {
	Type   EventType `json:"type"`
	UserID string    `json:"user_id"`
}

// PresenceUpdateOutbound é o evento de presença/status distribuído aos clientes.
// Status: online/offline/away automático (efêmeros) ou away/busy manual persistido.
type PresenceUpdateOutbound struct {
	Type          EventType `json:"type"`
	UserID        string    `json:"user_id"`
	Status        string    `json:"status"`                   //online/offline/away/busy
	StatusMessage *string   `json:"status_message,omitempty"` //mensagem pessoal
	Typing        *string   `json:"typing,omitempty"`         //frase de digitação personalizada
	Nickname      *string   `json:"nickname,omitempty"`       //apelido do usuário
}

// UserJoinOutbound é o evento de novo usuário distribuído aos clientes
// conectados após o registro (POST /auth/register).
type UserJoinOutbound struct {
	Type   EventType `json:"type"`
	UserID string    `json:"user_id"`
}

// RoleAddOutbound é o evento de atribuição de role a um usuário
// (POST /users/:user_id/roles), distribuído aos clientes conectados.
type RoleAddOutbound struct {
	Type   EventType `json:"type"`
	UserID string    `json:"user_id"`
	RoleID string    `json:"role_id"`
}

// RoleRemoveOutbound é o evento de remoção de role de um usuário
// (DELETE /users/:user_id/roles/:role_id), distribuído aos clientes conectados.
type RoleRemoveOutbound struct {
	Type   EventType `json:"type"`
	UserID string    `json:"user_id"`
	RoleID string    `json:"role_id"`
}

// RoleUpdateOutbound leva a mesma role devolvida por PUT /roles/:role_id.
type RoleUpdateOutbound struct {
	Type EventType   `json:"type"`
	Role models.Role `json:"role"`
}

// RoleDeleteOutbound informa a exclusão da role e de todas as suas atribuições.
type RoleDeleteOutbound struct {
	Type   EventType `json:"type"`
	RoleID string    `json:"role_id"`
}

// EmojiCreatedOutbound é o evento de criação de emoji (POST /emojis),
// distribuído a todos os clientes conectados (emojis são do servidor todo).
// O emoji vai sem a imagem: nenhum byte de imagem trafega no websocket, o
// cliente busca o conteúdo por GET /emojis.
type EmojiCreatedOutbound struct {
	Type  EventType    `json:"type"`
	Emoji EmojiSummary `json:"emoji"`
}

// EmojiSummary são os metadados de um emoji, com os mesmos nomes JSON de
// GET /emojis, exceto image_blob.
type EmojiSummary struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Format    string    `json:"format"`
	CreatedBy *string   `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// UserSettingsUpdateOutbound sincroniza as configurações apenas entre as
// conexões do próprio usuário.
type UserSettingsUpdateOutbound struct {
	Type     EventType           `json:"type"`
	Settings models.UserSettings `json:"settings"`
}

// DMUpdateOutbound atualiza a representação de uma conversa direta para o
// usuário alvo. É enviado em unicast porque last_read/unread são por usuário.
type DMUpdateOutbound struct {
	Type EventType                 `json:"type"`
	DM   models.DirectConversation `json:"dm"`
}

// PresenceSyncOutbound é a lista de membros online enviada ao cliente no
// estabelecimento de cada conexão (unicast).
type PresenceSyncOutbound struct {
	Type    EventType        `json:"type"`
	Members []PresenceMember `json:"members"`
}

// HeartbeatAckOutbound é o ack de keepalive enviado ao cliente.
type HeartbeatAckOutbound struct {
	Type EventType `json:"type"`
}

// ErrorOutbound é o evento de erro enviado ao cliente.
// Code omite o campo quando não há código legível por máquina.
type ErrorOutbound struct {
	Type    EventType `json:"type"`
	Message string    `json:"message"`
	Code    *string   `json:"code,omitempty"`
}

// NewNotificationOutbound é o evento de nova notificação enviado em unicast
// ao usuário notificado. ID é o id da row de notificação (ou um UUID efêmero
// quando a configuração 'all' gera evento sem row); UserID é o autor da
// mensagem; MessageContent é o conteúdo truncado a 512 caracteres.
type NewNotificationOutbound struct {
	Type           EventType `json:"type"`
	ID             string    `json:"id"`
	UserID         string    `json:"user_id"`
	MessageID      string    `json:"message_id"`
	MessageContent string    `json:"message_content"`
}

// ReadStateOutbound leva os avanços de leitura só às conexões de quem leu.
type ReadStateOutbound struct {
	Type  EventType          `json:"type"`
	Reads []models.ReadState `json:"reads"`
}
