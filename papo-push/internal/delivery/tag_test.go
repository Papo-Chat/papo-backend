package delivery

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestFCMBuildMessageTag verifica que a tag da mensagem vira a tag da
// notificação no Android, e que sem tag a mensagem sai como antes.
func TestFCMBuildMessageTag(t *testing.T) {
	d := &FCMDelivery{}
	target := Target{Token: "tok-1", Platform: "android"}

	tagged := d.buildMessage(Message{Title: "Ana", Body: "oi", Tag: "papo:c1:m1"}, target)
	if tagged.Android == nil || tagged.Android.Notification == nil || tagged.Android.Notification.Tag != "papo:c1:m1" {
		t.Fatalf("esperava a tag papo:c1:m1 na notificação do Android, obtive %+v", tagged.Android)
	}
	if tagged.Token != "tok-1" || tagged.Notification.Title != "Ana" || tagged.Notification.Body != "oi" {
		t.Fatalf("mensagem com tag mudou o resto: %+v", tagged)
	}

	plain := d.buildMessage(Message{Title: "Ana", Body: "oi"}, target)
	if plain.Android != nil {
		t.Fatalf("sem tag não deveria haver configuração de Android, obtive %+v", plain.Android)
	}
}

// TestRelaySendsTag verifica que a tag vai ao relay no campo opcional
// notification.tag, e que sem tag o campo não é enviado.
func TestRelaySendsTag(t *testing.T) {
	cases := []struct {
		name    string
		tag     string
		wantTag bool
	}{
		{"com tag", "papo:c1:m1", true},
		{"sem tag", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got struct {
				Notification map[string]string `json:"notification"`
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &got)
				writeJSON(w, map[string]interface{}{"results": []interface{}{}})
			}))
			defer server.Close()

			d := newTestRelay(t, relayTestConfig{url: server.URL, token: "test-token", timeout: 5 * time.Second})
			msg := testMsg()
			msg.Tag = tc.tag
			if _, err := d.Send(context.Background(), msg, []Target{{Token: "tok-1", Platform: "android"}}); err != nil {
				t.Fatalf("falha ao enviar: %v", err)
			}
			tag, has := got.Notification["tag"]
			if has != tc.wantTag || tag != tc.tag {
				t.Fatalf("notification = %v, esperado tag %q (presente=%v)", got.Notification, tc.tag, tc.wantTag)
			}
			if got.Notification["title"] == "" {
				t.Fatalf("notification sem título: %v", got.Notification)
			}
		})
	}
}
