package worker

import (
	"testing"

	"papo/push/internal/models"
)

// TestBuildMessageTag verifica a marca da notificação: o canal e a mensagem,
// em todos os modos de prévia, e nenhuma marca quando falta um dos dois.
func TestBuildMessageTag(t *testing.T) {
	payload := models.PushJobPayload{Type: "message", MessageID: "m1", ChannelID: "c1", Author: "Ana", Preview: "oi"}
	for _, preview := range []string{"full", "generic", "hidden"} {
		if got := buildMessage(payload, preview, "", false).Tag; got != "papo:c1:m1" {
			t.Fatalf("prévia %s: tag = %q, esperado papo:c1:m1", preview, got)
		}
	}
	for _, p := range []models.PushJobPayload{
		{Type: "message", MessageID: "m1", Author: "Ana"},
		{Type: "message", ChannelID: "c1", Author: "Ana"},
	} {
		if got := buildMessage(p, "full", "", false).Tag; got != "" {
			t.Fatalf("payload %+v: tag = %q, esperado vazia", p, got)
		}
	}
}
