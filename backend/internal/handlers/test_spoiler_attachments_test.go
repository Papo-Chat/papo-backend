package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"papo/internal/models"
	"papo/internal/services"
	"papo/internal/storage"
	"papo/internal/websocket"
)

// TestApplySpoilerAttachmentsField cobre a leitura do campo
// spoiler_attachments: índices válidos marcam os attachments na ordem das
// partes, ausência/vazio/null não marca nenhum, repetição é inofensiva e
// qualquer outra forma (JSON inválido, não inteiro, fora do intervalo) é
// rejeitada.
func TestApplySpoilerAttachmentsField(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		count   int
		want    []bool
		wantErr bool
	}{
		{name: "ausente", raw: "", count: 2, want: []bool{false, false}},
		{name: "só espaços", raw: "  ", count: 1, want: []bool{false}},
		{name: "null", raw: "null", count: 1, want: []bool{false}},
		{name: "array vazio", raw: "[]", count: 2, want: []bool{false, false}},
		{name: "array vazio sem attachments", raw: "[]", count: 0, want: []bool{}},
		{name: "primeiro e terceiro", raw: "[0,2]", count: 3, want: []bool{true, false, true}},
		{name: "fora de ordem", raw: " [ 2 , 0 ] ", count: 3, want: []bool{true, false, true}},
		{name: "repetido", raw: "[1,1,1]", count: 2, want: []bool{false, true}},
		{name: "JSON inválido", raw: "[0,", count: 2, wantErr: true},
		{name: "objeto", raw: `{"0":true}`, count: 2, wantErr: true},
		{name: "número solto", raw: "0", count: 2, wantErr: true},
		{name: "string", raw: `["0"]`, count: 2, wantErr: true},
		{name: "decimal", raw: "[0.5]", count: 2, wantErr: true},
		{name: "booleano", raw: "[true]", count: 2, wantErr: true},
		{name: "item null", raw: "[null]", count: 2, wantErr: true},
		{name: "null depois de um válido", raw: "[1,null]", count: 2, wantErr: true},
		{name: "negativo", raw: "[-1]", count: 2, wantErr: true},
		{name: "igual à quantidade", raw: "[2]", count: 2, wantErr: true},
		{name: "sem attachments", raw: "[0]", count: 0, wantErr: true},
		{name: "um válido e um fora", raw: "[0,5]", count: 2, wantErr: true},
		{name: "estouro de inteiro", raw: "[99999999999999999999]", count: 2, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			attachments := make([]services.AttachmentInput, tc.count)
			err := applySpoilerAttachmentsField(tc.raw, attachments)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("esperava erro para %q", tc.raw)
				}
				for i, a := range attachments {
					if a.Spoiler {
						t.Errorf("attachment %d marcado apesar do erro", i)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("erro inesperado para %q: %v", tc.raw, err)
			}
			for i, a := range attachments {
				if a.Spoiler != tc.want[i] {
					t.Errorf("attachment %d: spoiler %v, esperava %v", i, a.Spoiler, tc.want[i])
				}
			}
		})
	}
}

// spoilerFiles são três attachments com conteúdos distintos, na ordem das
// partes multipart.
func spoilerFiles() map[string][][2]string {
	return map[string][][2]string{"attachments": {
		{"um.txt", "primeiro anexo"},
		{"dois.txt", "segundo anexo"},
		{"tres.txt", "terceiro anexo"},
	}}
}

// assertSpoilers confere a marcação de spoiler de cada attachment, na ordem.
func assertSpoilers(t *testing.T, where string, attachments []models.MessageAttachment, want []bool) {
	t.Helper()
	if len(attachments) != len(want) {
		t.Fatalf("%s: esperava %d attachments, obtive %d", where, len(want), len(attachments))
	}
	for i, a := range attachments {
		if a.Spoiler != want[i] {
			t.Errorf("%s: attachment %d (%s): spoiler %v, esperava %v", where, i, a.OriginalFileName, a.Spoiler, want[i])
		}
	}
}

// TestCreateMessageRouteSpoilerAttachments garante que spoiler_attachments
// marca os attachments pelos índices das partes, que a marcação é gravada e
// devolvida na criação, na listagem, nas fixadas e na edição (que não a muda),
// e que o campo spoiler aparece também quando é false.
func TestCreateMessageRouteSpoilerAttachments(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))
	want := []bool{true, false, true}

	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID, "content": "com spoiler", "spoiler_attachments": "[0,2]"},
		spoilerFiles(), authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"spoiler":false`) {
		t.Errorf("esperava o campo spoiler presente também quando false: %s", rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	assertSpoilers(t, "criação", created.Attachments, want)

	for i, a := range created.Attachments {
		stored, err := storage.GetAttachmentByID(context.Background(), a.ID)
		if err != nil {
			t.Fatalf("GetAttachmentByID retornou erro: %v", err)
		}
		if stored.Spoiler != want[i] {
			t.Errorf("gravado: attachment %d: spoiler %v, esperava %v", i, stored.Spoiler, want[i])
		}
	}

	rec = do(t, e, http.MethodGet, "/channels/"+channel.ID+"/messages", nil, authCookie(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("listagem: esperava status 200, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var list models.MessageList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("falha ao decodificar listagem: %v", err)
	}
	if len(list.Messages) != 1 {
		t.Fatalf("listagem: esperava 1 mensagem, obtive %d", len(list.Messages))
	}
	assertSpoilers(t, "listagem", list.Messages[0].Attachments, want)

	rec = do(t, e, http.MethodPost, "/channels/"+channel.ID+"/messages/"+created.ID+"/pin", nil, authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("pin: esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	rec = do(t, e, http.MethodGet, "/channels/"+channel.ID+"/pinned", nil, authCookie(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("fixadas: esperava status 200, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var pinned models.PinnedMessageList
	if err := json.Unmarshal(rec.Body.Bytes(), &pinned); err != nil {
		t.Fatalf("falha ao decodificar fixadas: %v", err)
	}
	if len(pinned.Pinned) != 1 {
		t.Fatalf("fixadas: esperava 1 mensagem, obtive %d", len(pinned.Pinned))
	}
	assertSpoilers(t, "fixadas", pinned.Pinned[0].Attachments, want)

	body, _ := json.Marshal(map[string]string{"content": "editada"})
	rec = do(t, e, http.MethodPut, "/messages/"+created.ID, body, authCookie(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("edição: esperava status 200, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var edited models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &edited); err != nil {
		t.Fatalf("falha ao decodificar edição: %v", err)
	}
	assertSpoilers(t, "edição", edited.Attachments, want)
}

// TestCreateMessageRouteWithoutSpoilerAttachments garante que, sem o campo,
// nenhum attachment sai marcado.
func TestCreateMessageRouteWithoutSpoilerAttachments(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))

	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID}, spoilerFiles(), authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	assertSpoilers(t, "criação", created.Attachments, []bool{false, false, false})
}

// TestCreateMessageRouteInvalidSpoilerAttachments garante o 400 problem+json
// para spoiler_attachments inválido ou fora do intervalo, sem criar a
// mensagem.
func TestCreateMessageRouteInvalidSpoilerAttachments(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))

	for _, raw := range []string{"[0,", `["1"]`, "[1.5]", "[null]", "[-1]", "[3]"} {
		rec := doMultipart(t, e, http.MethodPost, "/messages",
			map[string]string{"channel_id": channel.ID, "content": "x", "spoiler_attachments": raw},
			spoilerFiles(), authCookie(token))
		assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerAttachmentsDetail)
	}

	// Sem attachments, qualquer índice está fora do intervalo.
	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID, "content": "x", "spoiler_attachments": "[0]"},
		nil, authCookie(token))
	assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerAttachmentsDetail)

	messages, err := storage.ListMessagesWithAttachmentsByChannel(context.Background(), channel.ID, nil, "", 10)
	if err != nil {
		t.Fatalf("falha ao listar mensagens: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("nenhuma mensagem deveria ter sido criada, obtive %d", len(messages))
	}
}

// TestWebhookExecuteSpoilerAttachments garante o mesmo campo no envio por
// webhook: marcação gravada e devolvida, e 400 para índice fora do intervalo.
func TestWebhookExecuteSpoilerAttachments(t *testing.T) {
	cleanServers(context.Background())
	e := newApp()
	ownerToken := webhookTestServer(t, e)
	channel := createChannelFor(t, "ch_wh_"+randHex(4))
	hook, hookToken := createWebhookViaRoute(t, e, ownerToken, channel.ID, "spoiler-hook")

	rec := doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte", "spoiler_attachments": "[1]"}, spoilerFiles(), hookToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	want := []bool{false, true, false}
	assertSpoilers(t, "webhook", created.Attachments, want)
	for i, a := range created.Attachments {
		stored, err := storage.GetAttachmentByID(context.Background(), a.ID)
		if err != nil {
			t.Fatalf("GetAttachmentByID retornou erro: %v", err)
		}
		if stored.Spoiler != want[i] {
			t.Errorf("gravado: attachment %d: spoiler %v, esperava %v", i, stored.Spoiler, want[i])
		}
	}

	rec = doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte", "spoiler_attachments": "[3]"}, spoilerFiles(), hookToken)
	assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerAttachmentsDetail)

	rec = doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte", "spoiler_attachments": "nao"}, spoilerFiles(), hookToken)
	assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerAttachmentsDetail)
}

// TestMessageEventCarriesSpoiler garante que o attachment do evento WS de
// mensagem nova (type "message") leva spoiler, também quando é false.
func TestMessageEventCarriesSpoiler(t *testing.T) {
	event := websocket.MessageOutbound{
		Type: websocket.EventTypeMessage,
		Attachments: []models.MessageAttachment{
			{ID: "a", Spoiler: true},
			{ID: "b"},
		},
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("falha ao serializar o evento: %v", err)
	}
	var decoded struct {
		Attachments []map[string]any `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("falha ao decodificar o evento: %v", err)
	}
	for i, want := range []bool{true, false} {
		got, ok := decoded.Attachments[i]["spoiler"]
		if !ok || got != want {
			t.Errorf("attachment %d: spoiler %v (presente: %v), esperava %v", i, got, ok, want)
		}
	}
}

// TestCreateMessageRouteSpoilerFileNamePrefix garante a convenção do Discord:
// arquivo com nome começando por SPOILER_ é gravado como spoiler sem o campo
// spoiler_attachments, com o nome intacto; spoiler_photo.png (minúsculo) não.
func TestCreateMessageRouteSpoilerFileNamePrefix(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))

	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID},
		map[string][][2]string{"attachments": {
			{"SPOILER_foto.png", "primeiro anexo"},
			{"normal.png", "segundo anexo"},
			{"spoiler_photo.png", "terceiro anexo"},
		}}, authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	want := []bool{true, false, false}
	assertSpoilers(t, "prefixo", created.Attachments, want)
	if created.Attachments[0].OriginalFileName != "SPOILER_foto.png" {
		t.Errorf("o nome deveria ficar intacto, obtive %q", created.Attachments[0].OriginalFileName)
	}
	for i, a := range created.Attachments {
		stored, err := storage.GetAttachmentByID(context.Background(), a.ID)
		if err != nil {
			t.Fatalf("GetAttachmentByID retornou erro: %v", err)
		}
		if stored.Spoiler != want[i] {
			t.Errorf("gravado: attachment %d: spoiler %v, esperava %v", i, stored.Spoiler, want[i])
		}
	}
}

// TestCreateMessageRouteSpoilerFileNamePrefixWithIndexes garante que prefixo
// e índice juntos convivem: o mesmo attachment pelos dois caminhos, e um por
// cada caminho.
func TestCreateMessageRouteSpoilerFileNamePrefixWithIndexes(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))

	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID, "spoiler_attachments": "[0,2]"},
		map[string][][2]string{"attachments": {
			{"SPOILER_um.png", "primeiro anexo"},
			{"SPOILER_dois.png", "segundo anexo"},
			{"tres.png", "terceiro anexo"},
			{"quatro.png", "quarto anexo"},
		}}, authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	assertSpoilers(t, "prefixo e índice", created.Attachments, []bool{true, true, true, false})
}

// TestWebhookExecuteSpoilerFileNamePrefix garante a convenção do Discord no
// envio por webhook (o caminho da ponte), sem spoiler_attachments.
func TestWebhookExecuteSpoilerFileNamePrefix(t *testing.T) {
	cleanServers(context.Background())
	e := newApp()
	ownerToken := webhookTestServer(t, e)
	channel := createChannelFor(t, "ch_wh_"+randHex(4))
	hook, hookToken := createWebhookViaRoute(t, e, ownerToken, channel.ID, "spoiler-prefix-hook")

	rec := doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte"},
		map[string][][2]string{"attachments": {
			{"spoiler_photo.png", "primeiro anexo"},
			{"SPOILER_photo.png", "segundo anexo"},
		}}, hookToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	assertSpoilers(t, "webhook", created.Attachments, []bool{false, true})
	if created.Attachments[1].OriginalFileName != "SPOILER_photo.png" {
		t.Errorf("o nome deveria ficar intacto, obtive %q", created.Attachments[1].OriginalFileName)
	}
}

// embedOnDois é o campo embeds com um embed que usa o segundo arquivo de
// spoilerFiles (dois.txt) como image.
const embedOnDois = `[{"title":"com imagem","image":{"attachment_name":"dois.txt"}}]`

// TestCreateMessageRouteSpoilerOnEmbedAttachment garante o 400 quando
// spoiler_attachments marca o attachment que um embed usa como image (a
// marcação se perderia e a mídia apareceria aberta no embed), sem criar a
// mensagem, e que marcar os outros attachments da mesma mensagem continua
// valendo.
func TestCreateMessageRouteSpoilerOnEmbedAttachment(t *testing.T) {
	e := newApp()
	userID, token := registerAndLogin(t, e)
	createServerFor(t, userID)
	channel := createChannelFor(t, "chn_"+randHex(4))

	rec := doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID, "content": "x", "embeds": embedOnDois, "spoiler_attachments": "[0,1]"},
		spoilerFiles(), authCookie(token))
	assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerOnEmbedAttachmentDetail)

	messages, err := storage.ListMessagesWithAttachmentsByChannel(context.Background(), channel.ID, nil, "", 10)
	if err != nil {
		t.Fatalf("falha ao listar mensagens: %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("nenhuma mensagem deveria ter sido criada, obtive %d", len(messages))
	}

	rec = doMultipart(t, e, http.MethodPost, "/messages",
		map[string]string{"channel_id": channel.ID, "content": "x", "embeds": embedOnDois, "spoiler_attachments": "[0,2]"},
		spoilerFiles(), authCookie(token))
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	// dois.txt é só mídia do embed: não entra nos attachments da mensagem.
	assertSpoilers(t, "criação", created.Attachments, []bool{true, true})
	if len(created.Embeds) != 1 || created.Embeds[0].Image == nil {
		t.Errorf("esperava um embed com a image de dois.txt: %s", rec.Body.String())
	}
}

// TestWebhookExecuteSpoilerOnEmbedAttachment garante, no envio por webhook, o
// mesmo 400 para spoiler_attachments num attachment usado por embed, e que o
// prefixo SPOILER_ num arquivo usado por embed continua aceito: a ponte
// repassa o nome que veio do Discord e a mensagem não pode ser recusada por
// isso.
func TestWebhookExecuteSpoilerOnEmbedAttachment(t *testing.T) {
	cleanServers(context.Background())
	e := newApp()
	ownerToken := webhookTestServer(t, e)
	channel := createChannelFor(t, "ch_wh_"+randHex(4))
	hook, hookToken := createWebhookViaRoute(t, e, ownerToken, channel.ID, "spoiler-embed-hook")

	rec := doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte", "embeds": embedOnDois, "spoiler_attachments": "[1]"},
		spoilerFiles(), hookToken)
	assertProblem(t, rec, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", spoilerOnEmbedAttachmentDetail)

	rec = doMultipartWithBearer(t, e, http.MethodPost, "/webhooks/"+hook.ID+"/messages",
		map[string]string{"content": "ponte", "embeds": `[{"title":"com imagem","image":{"attachment_name":"SPOILER_twist.png"}}]`},
		map[string][][2]string{"attachments": {
			{"um.txt", "primeiro anexo"},
			{"SPOILER_twist.png", "segundo anexo"},
		}}, hookToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("esperava status 201, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	var created models.MessageWithAttachment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("falha ao decodificar resposta: %v", err)
	}
	assertSpoilers(t, "webhook", created.Attachments, []bool{false})
	if len(created.Embeds) != 1 || created.Embeds[0].Image == nil {
		t.Errorf("esperava um embed com a image de SPOILER_twist.png: %s", rec.Body.String())
	}
}
