package delivery

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Nem uma notificação vazia pode ir ao FCM ou ao relay: em segundo
// plano é o app que decide se deve exibir algo.
func TestDataOnlyDelivery(t *testing.T) {
	msg := testMsg()
	msg.DataOnly = true
	msg.Tag = "papo:c1:m1"
	msg.Data["preview"] = "oi"
	target := Target{Token: "tok-1", Platform: "android"}
	check := func(body []byte) {
		t.Helper()
		var got struct {
			Notification json.RawMessage   `json:"notification"`
			Android      map[string]string `json:"android"`
			Data         map[string]string `json:"data"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if got.Notification != nil || len(got.Android) != 1 || got.Android["priority"] != "high" ||
			got.Data["message_id"] != "m1" || got.Data["preview"] != "oi" {
			t.Fatalf("push só com dados inesperado: %s", body)
		}
	}

	fcm := &FCMDelivery{}
	body, err := json.Marshal(fcm.buildMessage(msg, target))
	if err != nil {
		t.Fatal(err)
	}
	check(body)

	received := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- body
		writeJSON(w, relayResponse{Results: []relayResult{{Token: target.Token, Status: "sent"}}})
	}))
	defer server.Close()
	relay := newTestRelay(t, relayTestConfig{url: server.URL, timeout: 5 * time.Second})
	if res, err := relay.Send(t.Context(), msg, []Target{target}); err != nil || !res.AllSent() {
		t.Fatalf("envio ao relay: %+v, erro: %v", res, err)
	}
	check(<-received)
}
