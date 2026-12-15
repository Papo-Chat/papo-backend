package handlers

import (
	"encoding/json"
	"net/http"
	"testing"

	"papo/internal/models"
	"papo/internal/services"
	"papo/internal/storage"
	"papo/internal/websocket"

	ws "github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
)

func putSettings(t *testing.T, e *echo.Echo, token string, cfg models.UserConfig) {
	t.Helper()
	body, _ := json.Marshal(updateSettingsRequest{Config: cfg})
	rec := do(t, e, http.MethodPut, "/users/settings", body, authCookie(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /users/settings: %d %s", rec.Code, rec.Body.String())
	}
}

// A segunda sessão recebe a escolha pelo websocket e a recupera pelo
// whoami. Um PUT de cliente antigo não pode desfazer essa escolha.
func TestNotifyReplySyncsAcrossSessions(t *testing.T) {
	e := newApp()
	userID, token, _ := newSessionUser(t)
	second, _, err := services.CreateSessionConnection(testCtx(), userID)
	if err != nil {
		t.Fatal(err)
	}
	otherID, otherToken, _ := newSessionUser(t)
	other := openEventSocket(t, e, otherToken)
	conn := openEventSocket(t, e, second)
	readWSMessage(t, other) // presence_update da conexão acima

	checkEvent := func(conn *ws.Conn, id string, notify bool) {
		t.Helper()
		var event websocket.UserSettingsUpdateOutbound
		if err := json.Unmarshal(readWSMessage(t, conn), &event); err != nil {
			t.Fatal(err)
		}
		got := event.Settings.Config.NotifyReply
		if event.Type != websocket.EventTypeUserSettingsUpdate || event.Settings.UserID != id || got == nil || *got != notify {
			t.Fatalf("esperava atualização de %s com notifyReply=%v, obtive %+v", id, notify, event)
		}
	}

	cfg := models.DefaultUserConfig()
	cfg.NotifyReply = new(false)
	putSettings(t, e, token, cfg)
	checkEvent(conn, userID, false)
	// Se o evento vazou para outra conta, ele chega antes do próprio evento.
	putSettings(t, e, otherToken, models.DefaultUserConfig())
	checkEvent(other, otherID, true)

	rec := do(t, e, http.MethodPut, "/users/settings", validSettingsBody(), authCookie(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /users/settings: %d %s", rec.Code, rec.Body.String())
	}
	checkEvent(conn, userID, false)
	rec = do(t, e, http.MethodGet, "/auth/whoami", nil, authCookie(second))
	var me whoamiResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &me) != nil {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}
	cfg = me.Settings.Config
	if cfg.NotifyReply == nil || *cfg.NotifyReply || cfg.Theme != "dark" {
		t.Fatalf("esperava notifyReply=false e theme=dark, obtive %+v", cfg)
	}

	cfg.NotifyReply = new(true)
	putSettings(t, e, second, cfg)
	checkEvent(conn, userID, true)
}

// O padrão é de quem responde. A escolha no envio vale só para aquela
// mensagem, e o histórico guarda o valor que valia no envio.
func TestNotifyReplyOverrideDoesNotChangeAccount(t *testing.T) {
	e := newApp()
	ownerID, token, _ := newSessionUser(t)
	otherID, _, _ := newSessionUser(t)
	createServerFor(t, ownerID)
	channel := createChannelFor(t, "chn_"+randHex(4))
	target := storageMustCreateMessage(t, channel.ID, otherID)
	hook, hookToken := createWebhookViaRoute(t, e, token, channel.ID, "reply-hook")

	cfg := models.DefaultUserConfig()
	cfg.NotifyReply = new(false)
	putSettings(t, e, token, cfg)

	send := func(override string, want bool) string {
		t.Helper()
		fields := map[string]string{"channel_id": channel.ID, "content": "resposta", "reply_to": target}
		if override != "" {
			fields["notify_reply"] = override
		}
		rec := doMultipart(t, e, http.MethodPost, "/messages", fields, nil, authCookie(token))
		var reply replyPayload
		if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || !reply.repliesTo(target, want) {
			t.Fatalf("notify_reply=%q: esperava %v, obtive %d %s", override, want, rec.Code, rec.Body.String())
		}
		return reply.ID
	}
	quiet := send("", false)
	send("true", true)
	send("", false)

	rec := doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "resposta", "reply_to": target}, nil, hookToken)
	var reply replyPayload
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || !reply.repliesTo(target, true) {
		t.Fatalf("webhook não deve herdar a preferência do criador: %s", rec.Body.String())
	}

	cfg.NotifyReply = new(true)
	putSettings(t, e, token, cfg)
	send("", true)
	stored, err := storage.GetMessageByID(testCtx(), quiet)
	if err != nil || stored.NotifyReply {
		t.Fatalf("mudança de preferência afetou resposta anterior: notify_reply=%v, erro: %v", stored.NotifyReply, err)
	}
}
