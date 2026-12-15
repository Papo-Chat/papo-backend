package worker

import (
	"maps"
	"strings"
	"testing"
	"unicode/utf8"

	"papo/push/internal/models"
)

// A entrega só com dados mantém os mesmos identificadores e o mesmo
// contexto da notificação. Só a prévia de texto depende do modo full.
func TestDataOnlyPreview(t *testing.T) {
	p := models.PushJobPayload{
		Type: "message", MessageID: "m1", ChannelID: "c1", NotificationID: new("n1"),
		Author: "Ana", Preview: "oi", ServerURL: "https://papo.example",
		ServerName: "Papo", ChannelName: "geral", AuthorName: "Ana",
		AuthorAvatarPublicURL: "https://papo.example/users/u1/avatar",
	}
	for _, mode := range []string{"full", "generic", "hidden"} {
		want := buildMessage(p, mode, "u2", false).Data
		if mode == "full" {
			want["preview"] = p.Preview
		}
		got := buildMessage(p, mode, "u2", true).Data
		if !maps.Equal(got, want) {
			t.Errorf("%s: dados = %v, esperado %v", mode, got, want)
		}
	}
}

func TestDataOnlyFitsPreview(t *testing.T) {
	p := models.PushJobPayload{Type: "message", MessageID: "m1", ChannelID: "c1",
		Preview: strings.Repeat("🙂<&", 1000)}
	msg := buildMessage(p, "full", "u2", true)
	got := msg.Data["preview"]
	if got == "" || !utf8.ValidString(got) || !strings.HasPrefix(p.Preview, got) || messageBytes(msg) > maxMessageBytes {
		t.Fatalf("prévia de %d bytes, mensagem de %d bytes", len(got), messageBytes(msg))
	}
}
