package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"papo/internal/models"
	"papo/internal/storage"

	"github.com/labstack/echo/v4"
)

func putChannelReads(t *testing.T, e *echo.Echo, token string, reads []models.ChannelRead, status int) []models.ReadState {
	t.Helper()
	body, _ := json.Marshal(reads)
	rec := do(t, e, http.MethodPut, "/channels/read", body, authCookie(token))
	if rec.Code != status {
		t.Fatalf("PUT /channels/read: esperava %d, obtive %d: %s", status, rec.Code, rec.Body.String())
	}
	var states []models.ReadState
	if status == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &states); err != nil {
			t.Fatal(err)
		}
	}
	return states
}

// A resposta traz todos os canais na ordem pedida. O evento só traz os
// avanços, mesmo quando uma tentativa atrasada chega de outro dispositivo.
func TestMarkChannelsRead(t *testing.T) {
	e := newApp()
	userID, token, _ := newSessionUser(t)
	other, _, _ := newSessionUser(t)
	createServerFor(t, userID)
	a := createChannelFor(t, "chn_"+randHex(4))
	b := createChannelFor(t, "chn_"+randHex(4))
	first := createNotificationMessage(t, a.ID, other, userID, "primeira")
	next := createNotificationMessage(t, a.ID, other, userID, "segunda")
	last := createNotificationMessage(t, a.ID, other, userID, "terceira")
	second := createNotificationMessage(t, b.ID, other, userID, "outro canal")
	newer := createNotificationMessage(t, b.ID, other, userID, "nova")
	conn := openEventSocket(t, e, token)

	reads := []models.ChannelRead{{ChannelID: b.ID, MessageID: second.ID}, {ChannelID: a.ID, MessageID: next.ID}}
	states := putChannelReads(t, e, token, reads, http.StatusOK)
	if len(states) != 2 || states[0].MessageID != second.ID || states[1].MessageID != next.ID ||
		!states[1].MessageCreatedAt.Equal(next.CreatedAt) || states[1].LastReadAt.IsZero() {
		t.Fatalf("posições inesperadas: %+v", states)
	}
	if got := readStateEvent(t, conn); !reflect.DeepEqual(got, states) {
		t.Fatalf("evento = %+v, esperado %+v", got, states)
	}
	list := getUserNotifications(t, e, token, userID)
	if len(list.Notifications) != 5 {
		t.Fatalf("esperava 5 notificações, obtive %d", len(list.Notifications))
	}
	for _, n := range list.Notifications {
		if want := n.MessageID != last.ID && n.MessageID != newer.ID; n.Read != want {
			t.Errorf("mensagem %s: read = %v", n.MessageID, n.Read)
		}
	}

	if got := putChannelReads(t, e, token, reads, http.StatusOK); !reflect.DeepEqual(got, states) {
		t.Fatalf("repetir o lote alterou as posições: %+v", got)
	}
	reads[0].MessageID = newer.ID
	reads[1].MessageID = first.ID
	got := putChannelReads(t, e, token, reads, http.StatusOK)
	if len(got) != 2 || got[0].MessageID != newer.ID || !reflect.DeepEqual(got[1], states[1]) {
		t.Fatalf("leitura atrasada: %+v", got)
	}
	if event := readStateEvent(t, conn); !reflect.DeepEqual(event, got[:1]) {
		t.Fatalf("só o canal que avançou deveria aparecer: %+v", event)
	}
}

func TestMarkChannelsReadRejectsInvalidBatch(t *testing.T) {
	e := newApp()
	userID, token, _ := newSessionUser(t)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))
	read := models.ChannelRead{ChannelID: channel.ID, MessageID: storageMustCreateMessage(t, channel.ID, userID)}
	for _, reads := range [][]models.ChannelRead{
		{}, make([]models.ChannelRead, 501), {{ChannelID: channel.ID, MessageID: "inválido"}},
		{read, {ChannelID: strings.ToUpper(channel.ID), MessageID: read.MessageID}},
	} {
		putChannelReads(t, e, token, reads, http.StatusBadRequest)
	}
	rec := do(t, e, http.MethodPut, "/channels/read", []byte("[]"), nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sem autenticação: %d", rec.Code)
	}
}

func TestMarkChannelsReadRollsBackInaccessibleBatch(t *testing.T) {
	e := newApp()
	owner, _, _ := newSessionUser(t)
	reader, token, _ := newSessionUser(t)
	createServerFor(t, owner)
	open := createChannelFor(t, "chn_"+randHex(4))
	private := createChannelFor(t, "chn_"+randHex(4))
	msg := createNotificationMessage(t, open.ID, owner, reader, "aberta")
	hidden := storageMustCreateMessage(t, private.ID, owner)
	role := createRoleFor(t, models.RolePermissions{})
	if _, err := storage.UpdateChannelPermissions(testCtx(), private.ID, role.ID, models.ChannelPermission{ReadChannel: true}); err != nil {
		t.Fatal(err)
	}
	dm, _, err := storage.CreateOrShowDirectConversation(testCtx(), owner, reader)
	if err != nil {
		t.Fatal(err)
	}
	direct := models.ChannelRead{ChannelID: dm, MessageID: storageMustCreateMessage(t, dm, owner)}
	valid := models.ChannelRead{ChannelID: open.ID, MessageID: msg.ID}
	for _, invalid := range []models.ChannelRead{
		{ChannelID: private.ID, MessageID: hidden},
		{ChannelID: dm, MessageID: msg.ID},
	} {
		putChannelReads(t, e, token, []models.ChannelRead{valid, invalid}, http.StatusNotFound)
	}
	putChannelReads(t, e, token, []models.ChannelRead{direct}, http.StatusOK)
	if err := storage.CreateUserBlock(testCtx(), reader, owner); err != nil {
		t.Fatal(err)
	}
	putChannelReads(t, e, token, []models.ChannelRead{valid, direct}, http.StatusNotFound)
	if _, err := storage.GetLastReadMessage(testCtx(), reader, open.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("leitura parcial: %v", err)
	}
	list := getUserNotifications(t, e, token, reader)
	if len(list.Notifications) != 1 || list.Notifications[0].Read {
		t.Fatalf("o lote recusado alterou as notificações: %+v", list)
	}
}
