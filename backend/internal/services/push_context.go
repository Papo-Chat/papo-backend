package services

import (
	"strings"
	"unicode/utf8"

	"papo/internal/models"
)

// Limites, em bytes, dos nomes que vão no push. O FCM aceita até 4096 bytes
// por mensagem; os nomes têm teto fixo e o que sobra fica para a URL da
// imagem e a prévia, que o papo-push corta (budget em worker.fitMessage).
const (
	pushServerNameMaxBytes  = 128
	pushChannelNameMaxBytes = 128
	pushAuthorNameMaxBytes  = 256
	// URL de imagem externa acima disso não vai no push.
	pushExternalAvatarMaxLength = 512
	// Caracteres do sha da mídia usados como versão na URL da imagem do
	// usuário: muda quando a imagem muda, para o app não reaproveitar a antiga.
	pushAvatarVersionLength = 12
)

// pushContext é o contexto de exibição de um push: o que o app precisa para
// montar a notificação sem abrir a conta.
type pushContext struct {
	ServerURL       string
	ServerName      string
	ChannelType     string
	ChannelName     string
	AuthorName      string
	AuthorAvatarURL string
}

// buildPushContext monta o contexto de exibição do push. publicURL vazia
// desliga o recurso (contexto vazio, payload como antes). server, channel e
// author podem ser nil quando a busca falhou: o campo correspondente fica
// vazio. Em conversa direta o nome interno do canal ("dm:<uuid>") nunca sai.
func buildPushContext(publicURL string, server *models.Server, channel *models.Channel, message models.Message, author *models.User) pushContext {
	if publicURL == "" {
		return pushContext{}
	}
	pc := pushContext{ServerURL: publicURL}
	if server != nil {
		pc.ServerName = truncateBytes(strings.TrimSpace(server.Name), pushServerNameMaxBytes)
	}
	if channel != nil {
		pc.ChannelType = channel.Type
		if channel.Type != "dm" {
			pc.ChannelName = truncateBytes(strings.TrimSpace(channel.Name), pushChannelNameMaxBytes)
		}
	}

	isWebhook := message.WebhookID != nil && *message.WebhookID != ""
	switch {
	case isWebhook:
		if message.ExternalAuthor != nil {
			pc.AuthorName = truncateBytes(strings.TrimSpace(message.ExternalAuthor.Name), pushAuthorNameMaxBytes)
			pc.AuthorAvatarURL = publicAvatarURL(publicURL, message.ExternalAuthor.AvatarURL)
		}
	case author != nil:
		name := author.Username
		if author.Nickname != nil && strings.TrimSpace(*author.Nickname) != "" {
			name = strings.TrimSpace(*author.Nickname)
		}
		pc.AuthorName = truncateBytes(name, pushAuthorNameMaxBytes)
		if author.AvatarMedia != nil && *author.AvatarMedia != "" {
			pc.AuthorAvatarURL = publicURL + "/users/" + author.ID + "/avatar"
			if version := avatarVersion(*author.AvatarMedia); version != "" {
				pc.AuthorAvatarURL += "?v=" + version
			}
		}
	}
	return pc
}

// publicAvatarURL resolve o avatar_url de um autor de webhook para uma URL
// completa: o caminho relativo da imagem do próprio webhook ganha o endereço
// público; uma URL externa vai como veio, se não passar do limite.
func publicAvatarURL(publicURL, avatarURL string) string {
	switch {
	case avatarURL == "":
		return ""
	case strings.HasPrefix(avatarURL, "/") && !strings.HasPrefix(avatarURL, "//"):
		return publicURL + avatarURL
	case len(avatarURL) > pushExternalAvatarMaxLength:
		return ""
	default:
		return avatarURL
	}
}

// avatarVersion é o começo do sha da mídia, só se for hexadecimal.
func avatarVersion(sha string) string {
	if len(sha) < pushAvatarVersionLength {
		return ""
	}
	version := strings.ToLower(sha[:pushAvatarVersionLength])
	if strings.Trim(version, "0123456789abcdef") != "" {
		return ""
	}
	return version
}

// truncateBytes corta s em no máximo max bytes sem partir um caractere.
func truncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
