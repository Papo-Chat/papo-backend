package services

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"papo/internal/models"
)

const pushTestPublicURL = "https://papo.example"

// TestBuildPushContextOffWithoutPublicURL: sem PUBLIC_URL o contexto é vazio e
// o payload não ganha nenhuma chave nova.
func TestBuildPushContextOffWithoutPublicURL(t *testing.T) {
	authorID := "11111111-1111-4111-8111-111111111111"
	sha := "abcdef0123456789abcdef"
	message := models.Message{ID: "m1", ChannelID: "c1", AuthorID: &authorID}
	pc := buildPushContext("", &models.Server{Name: "S"}, &models.Channel{Name: "geral", Type: "text"},
		message, &models.User{ID: authorID, Username: "ana", AvatarMedia: &sha})
	if pc != (pushContext{}) {
		t.Fatalf("contexto deveria ser vazio: %+v", pc)
	}
	raw := buildPushJobPayload(nil, message, "ana", "oi", pc)
	var fields map[string]any
	_ = json.Unmarshal([]byte(raw), &fields)
	for _, key := range []string{"server_url", "server_name", "channel_type", "channel_name", "author_name", "author_avatar_public_url"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("%s não deveria ir no payload sem PUBLIC_URL: %s", key, raw)
		}
	}
}

// TestBuildPushContextUser: usuário com apelido e imagem leva o apelido e a URL
// completa da imagem, com a versão do sha.
func TestBuildPushContextUser(t *testing.T) {
	authorID := "11111111-1111-4111-8111-111111111111"
	sha := "ABCDEF0123456789abcdef"
	nickname := "  Ana Maria "
	message := models.Message{ID: "m1", ChannelID: "c1", AuthorID: &authorID}
	pc := buildPushContext(pushTestPublicURL, &models.Server{Name: "Servidor"}, &models.Channel{Name: "geral", Type: "text"},
		message, &models.User{ID: authorID, Username: "ana", Nickname: &nickname, AvatarMedia: &sha})
	want := pushContext{
		ServerURL: pushTestPublicURL, ServerName: "Servidor", ChannelType: "text", ChannelName: "geral",
		AuthorName:      "Ana Maria",
		AuthorAvatarURL: pushTestPublicURL + "/users/" + authorID + "/avatar?v=abcdef012345",
	}
	if pc != want {
		t.Fatalf("contexto errado:\n got %+v\nwant %+v", pc, want)
	}
	p := decodePushJobPayload(t, buildPushJobPayload(nil, message, "ana", "oi", pc))
	if p.ServerURL != want.ServerURL || p.AuthorAvatarPublicURL != want.AuthorAvatarURL || p.AuthorName != "Ana Maria" ||
		p.AuthorAvatarURL != "" || p.Author != "ana" {
		t.Fatalf("payload errado: %+v", p)
	}
}

// TestBuildPushContextUserWithoutAvatar: sem imagem nem apelido, só o nome de usuário.
func TestBuildPushContextUserWithoutAvatar(t *testing.T) {
	authorID := "11111111-1111-4111-8111-111111111111"
	message := models.Message{ID: "m1", ChannelID: "c1", AuthorID: &authorID}
	pc := buildPushContext(pushTestPublicURL, nil, nil, message, &models.User{ID: authorID, Username: "ana"})
	if pc.AuthorName != "ana" || pc.AuthorAvatarURL != "" || pc.ServerName != "" || pc.ChannelType != "" {
		t.Fatalf("contexto errado: %+v", pc)
	}
}

// TestBuildPushContextWebhook: a imagem própria do webhook (caminho relativo)
// ganha o endereço público; uma URL externa vai como veio; uma longa demais não vai.
func TestBuildPushContextWebhook(t *testing.T) {
	webhookID := "22222222-2222-4222-8222-222222222222"
	long := "https://cdn.discordapp.com/avatars/1/" + strings.Repeat("a", pushExternalAvatarMaxLength) + ".png"
	for _, tc := range []struct{ avatar, want string }{
		{webhookAvatarPath(webhookID), pushTestPublicURL + "/webhooks/" + webhookID + "/avatar"},
		{"https://cdn.discordapp.com/avatars/1/abc.png", "https://cdn.discordapp.com/avatars/1/abc.png"},
		{long, ""},
		{"", ""},
	} {
		message := models.Message{
			ID: "m2", ChannelID: "c1", WebhookID: &webhookID,
			ExternalAuthor: &models.ExternalAuthor{Name: "Bot", AvatarURL: tc.avatar},
		}
		pc := buildPushContext(pushTestPublicURL, nil, &models.Channel{Name: "geral", Type: "text"}, message, nil)
		if pc.AuthorName != "Bot" || pc.AuthorAvatarURL != tc.want {
			t.Fatalf("avatar %q: contexto errado: %+v", tc.avatar, pc)
		}
	}
}

// TestBuildPushContextDirectMessage: em conversa direta o nome interno do canal não sai.
func TestBuildPushContextDirectMessage(t *testing.T) {
	authorID := "11111111-1111-4111-8111-111111111111"
	message := models.Message{ID: "m1", ChannelID: "c1", AuthorID: &authorID}
	pc := buildPushContext(pushTestPublicURL, &models.Server{Name: "S"}, &models.Channel{Name: "dm:" + authorID, Type: "dm"},
		message, &models.User{ID: authorID, Username: "ana"})
	if pc.ChannelType != "dm" || pc.ChannelName != "" {
		t.Fatalf("conversa direta vazou o nome do canal: %+v", pc)
	}
}

// TestBuildPushContextTruncatesNames: servidor e canal em 128 bytes, quem
// escreveu em 256, sem partir um caractere.
func TestBuildPushContextTruncatesNames(t *testing.T) {
	webhookID := "22222222-2222-4222-8222-222222222222"
	name := strings.Repeat("é", 200) // 400 bytes
	message := models.Message{
		ID: "m2", ChannelID: "c1", WebhookID: &webhookID,
		ExternalAuthor: &models.ExternalAuthor{Name: name},
	}
	pc := buildPushContext(pushTestPublicURL, &models.Server{Name: name}, &models.Channel{Name: name, Type: "text"}, message, nil)
	for _, tc := range []struct {
		field string
		value string
		max   int
	}{{"server", pc.ServerName, 128}, {"channel", pc.ChannelName, 128}, {"author", pc.AuthorName, 256}} {
		if len(tc.value) != tc.max || !utf8.ValidString(tc.value) {
			t.Fatalf("%s: %d bytes, válido=%v", tc.field, len(tc.value), utf8.ValidString(tc.value))
		}
	}
	if got := truncateBytes("aé", 2); got != "a" {
		t.Fatalf("truncateBytes partiu um caractere: %q", got)
	}
}
