package services

import (
	"encoding/json"
	"testing"

	"papo/internal/models"
)

// decodePushJobPayload lê o payload que buildPushJobPayload gravaria na outbox.
func decodePushJobPayload(t *testing.T, raw string) models.PushJobPayload {
	t.Helper()
	var p models.PushJobPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("payload ilegível: %v (%s)", err, raw)
	}
	return p
}

// TestBuildPushJobPayloadUserAuthor: mensagem de usuário leva author_id e nada do webhook.
func TestBuildPushJobPayloadUserAuthor(t *testing.T) {
	authorID := "11111111-1111-4111-8111-111111111111"
	message := models.Message{ID: "m1", ChannelID: "c1", AuthorID: &authorID}
	p := decodePushJobPayload(t, buildPushJobPayload(nil, message, "ana", "oi", pushContext{}))
	if p.AuthorID != authorID || p.WebhookID != "" || p.AuthorAvatarURL != "" {
		t.Fatalf("autor errado: %+v", p)
	}
	if p.MessageID != "m1" || p.ChannelID != "c1" || p.Author != "ana" || p.Preview != "oi" {
		t.Fatalf("campos de sempre mudaram: %+v", p)
	}
}

// TestBuildPushJobPayloadWebhookAuthor: mensagem de webhook leva webhook_id e o
// avatar_url do autor externo, e nunca author_id.
func TestBuildPushJobPayloadWebhookAuthor(t *testing.T) {
	webhookID := "22222222-2222-4222-8222-222222222222"
	message := models.Message{
		ID: "m2", ChannelID: "c1", WebhookID: &webhookID,
		ExternalAuthor: &models.ExternalAuthor{Name: "Bot", AvatarURL: webhookAvatarPath(webhookID)},
	}
	p := decodePushJobPayload(t, buildPushJobPayload(nil, message, "Bot", "", pushContext{}))
	if p.WebhookID != webhookID || p.AuthorAvatarURL != "/webhooks/"+webhookID+"/avatar" || p.AuthorID != "" {
		t.Fatalf("autor do webhook errado: %+v", p)
	}
}

// TestBuildPushJobPayloadWebhookWithoutExternalAuthor: sem autor externo vai só o webhook_id.
func TestBuildPushJobPayloadWebhookWithoutExternalAuthor(t *testing.T) {
	webhookID := "33333333-3333-4333-8333-333333333333"
	message := models.Message{ID: "m3", ChannelID: "c1", WebhookID: &webhookID}
	raw := buildPushJobPayload(nil, message, "", "x", pushContext{})
	p := decodePushJobPayload(t, raw)
	if p.WebhookID != webhookID || p.AuthorAvatarURL != "" || p.AuthorID != "" {
		t.Fatalf("autor do webhook errado: %+v", p)
	}
	var fields map[string]any
	_ = json.Unmarshal([]byte(raw), &fields)
	if _, ok := fields["author_avatar_url"]; ok {
		t.Fatalf("author_avatar_url vazio não deveria ir no payload: %s", raw)
	}
}
