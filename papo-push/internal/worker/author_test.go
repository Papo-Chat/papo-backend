package worker

import (
	"testing"

	"papo/push/internal/models"
)

// TestBuildMessageCarriesAuthor: os ids de quem escreveu vão nos dados do push.
func TestBuildMessageCarriesAuthor(t *testing.T) {
	payload := models.PushJobPayload{
		Type: "message", MessageID: "m1", ChannelID: "c1", Author: "Bot", Preview: "oi",
		WebhookID: "w1", AuthorAvatarURL: "/webhooks/w1/avatar",
	}
	data := buildMessage(payload, "full", "", false).Data
	if data["webhook_id"] != "w1" || data["author_avatar_url"] != "/webhooks/w1/avatar" {
		t.Fatalf("dados sem o autor: %v", data)
	}
	if _, ok := data["author_id"]; ok {
		t.Fatalf("author_id vazio não deveria ir: %v", data)
	}
}

// TestBuildMessageOldJobWithoutAuthor: um job antigo, sem os campos, sai como antes.
func TestBuildMessageOldJobWithoutAuthor(t *testing.T) {
	payload := models.PushJobPayload{Type: "message", MessageID: "m1", ChannelID: "c1", Author: "Ana", Preview: "oi"}
	data := buildMessage(payload, "full", "", false).Data
	want := map[string]string{"type": "message", "message_id": "m1", "channel_id": "c1"}
	if len(data) != len(want) {
		t.Fatalf("dados mudaram: %v", data)
	}
	for k, v := range want {
		if data[k] != v {
			t.Fatalf("dados mudaram: %v", data)
		}
	}
}
