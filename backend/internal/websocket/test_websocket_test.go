package websocket

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"papo/internal/models"
	"papo/internal/services"
	"papo/internal/storage"

	ws "github.com/gorilla/websocket"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// migrationsDir é o caminho relativo ao diretório deste pacote (backend/internal/websocket/test_websocket).
const migrationsDir = "../../../migrations"

// defaultDatabaseURL corresponde aos padrões do infra/docker-compose.yml.
const defaultDatabaseURL = "postgres://papo:papo123@localhost:5432/papo"

// wsReadTimeout é a espera máxima por um evento que deveria chegar.
const wsReadTimeout = 5 * time.Second

// wsNoEventTimeout é a janela usada para afirmar que nenhum evento chegou.
const wsNoEventTimeout = 700 * time.Millisecond

func TestMain(m *testing.M) {
	os.Exit(runWebsocketTests(m))
}

// runWebsocketTests prepara um banco temporário com as migrations do projeto,
// inicializa o storage contra ele, executa os testes e remove o banco ao final
// (mesmo padrão dos demais pacotes de teste).
func runWebsocketTests(m *testing.M) int {
	baseURL := testDatabaseURL()

	baseDB, err := sql.Open("pgx", baseURL)
	if err != nil {
		fmt.Printf("testes de websocket ignorados: falha ao abrir conexão: %v\n", err)
		return 0
	}
	defer baseDB.Close()

	if err := ping(baseDB); err != nil {
		fmt.Printf("testes de websocket ignorados: não foi possível conectar ao PostgreSQL (%v). Inicie o PostgreSQL (infra/docker-compose.yml) ou defina TEST_DATABASE_URL/DATABASE_URL.\n", err)
		return 0
	}

	removeOldTempDatabases(baseDB)

	tempDBName, err := createTempDatabase(baseDB)
	if err != nil {
		fmt.Printf("testes de websocket ignorados: falha ao criar banco temporário: %v\n", err)
		return 0
	}
	defer dropTempDatabase(baseDB, tempDBName)

	tempURL, err := withDatabase(baseURL, tempDBName)
	if err != nil {
		fmt.Printf("testes de websocket ignorados: %v\n", err)
		return 0
	}

	tempDB, err := sql.Open("pgx", tempURL)
	if err != nil {
		fmt.Printf("testes de websocket ignorados: %v\n", err)
		return 0
	}
	defer tempDB.Close()

	if err := ping(tempDB); err != nil {
		fmt.Printf("testes de websocket ignorados: falha ao conectar no banco temporário: %v\n", err)
	}

	if err := applyMigrations(tempDB); err != nil {
		fmt.Printf("testes de websocket FALHARAM na preparação: %v\n", err)
		return 1
	}

	if err := storage.InitDB(tempURL); err != nil {
		fmt.Printf("testes de websocket FALHARAM na preparação: %v\n", err)
		return 1
	}

	code := m.Run()

	storage.CloseDB()
	return code
}

// --- infraestrutura de teste ---

// newWSHub cria um Hub com o loop Run ativo e o encerra no final do teste.
func newWSHub(t *testing.T) *Hub {
	t.Helper()
	hub := NewHub()
	go hub.Run()
	t.Cleanup(func() { hub.Shutdown() })
	return hub
}

// wsTestUser é o perfil persistido de um usuário de teste, carregado na
// conexão (mesmo fluxo do handler GET /ws).
type wsTestUser struct {
	statusMessage   *string
	typing          *string
	nickname        *string
	persistedStatus *string
}

// wsTestServer é um servidor HTTP de teste que faz o upgrade para WebSocket e
// registra a conexão no Hub com o usuário informado no query param "user"
// (mesmo fluxo do handler GET /ws, sem a autenticação JWT).
type wsTestServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	clients []*Client
}

func newWSTestServer(t *testing.T, hub *Hub, users map[string]*wsTestUser) *wsTestServer {
	t.Helper()
	environment := &wsTestServer{}
	upgrader := ws.Upgrader{}
	environment.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID := r.URL.Query().Get("user")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		var statusMessage, typing, nickname, persistedStatus *string
		if users != nil {
			if u := users[userID]; u != nil {
				statusMessage = u.statusMessage
				typing = u.typing
				nickname = u.nickname
				persistedStatus = u.persistedStatus
			}
		}
		client := Connect(hub, conn, userID, statusMessage, typing, nickname, persistedStatus)
		environment.mu.Lock()
		environment.clients = append(environment.clients, client)
		environment.mu.Unlock()
	}))
	t.Cleanup(environment.srv.Close)
	return environment
}

// dial conecta um cliente websocket ao servidor de teste como o usuário dado.
func (s *wsTestServer) dial(t *testing.T, userID string) *ws.Conn {
	t.Helper()
	wsURL := "ws://" + s.srv.Listener.Addr().String() + "/?user=" + userID
	conn, _, err := ws.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("falha ao conectar o cliente websocket (user=%s): %v", userID, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// clientAt retorna o cliente registrado no Hub na posição informada
// (ordem das conexões do servidor de teste).
func (s *wsTestServer) clientAt(t *testing.T, index int) *Client {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if index < 0 || index >= len(s.clients) {
		t.Fatalf("índice %d fora do intervalo de clientes registrados (%d)", index, len(s.clients))
	}
	return s.clients[index]
}

func setClientLastActivity(c *Client, at time.Time) {
	c.activityMu.Lock()
	c.lastActivityAt = at
	c.activityMu.Unlock()
}

// wsEvent é a visão genérica dos eventos outbound usada pelas asserções.
type wsEvent struct {
	Type          string          `json:"type"`
	Message       string          `json:"message"`
	Code          *string         `json:"code"`
	ID            string          `json:"id"`
	ChannelID     string          `json:"channel_id"`
	AuthorID      string          `json:"author_id"`
	Content       string          `json:"content"`
	UserID        string          `json:"user_id"`
	IsTyping      bool            `json:"is_typing"`
	Status        string          `json:"status"`
	StatusMessage *string         `json:"status_message"`
	Typing        *string         `json:"typing"`
	Nickname      *string         `json:"nickname"`
	Members       []wsEventMember `json:"members"`

	// voice_joined
	ReceiveSlots map[string]int `json:"receive_slots"`
}

type wsEventMember struct {
	UserID        string  `json:"user_id"`
	Status        string  `json:"status"`
	StatusMessage *string `json:"status_message"`
}

// readEvent lê o próximo evento da conexão, falhando se ele não chegar a tempo.
func readEvent(t *testing.T, conn *ws.Conn) wsEvent {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("falha ao ler evento websocket: %v", err)
	}
	var event wsEvent
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatalf("falha ao decodificar o evento %s: %v", data, err)
	}
	return event
}

// expectNoEvent afirma que nenhum evento chega dentro do timeout.
// Atenção: um timeout de leitura corrompe o estado da conexão no gorilla
// (toda leitura subsequente retorna o erro em cache), então use apenas em
// conexões que não serão lidas novamente.
func expectNoEvent(t *testing.T, conn *ws.Conn, timeout time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(timeout))
	if _, data, err := conn.ReadMessage(); err == nil {
		t.Fatalf("esperava sem evento, mas recebeu: %s", data)
	}
}

// sendRaw envia uma mensagem de texto crua para o servidor.
func sendRaw(t *testing.T, conn *ws.Conn, raw string) {
	t.Helper()
	if err := conn.WriteMessage(ws.TextMessage, []byte(raw)); err != nil {
		t.Fatalf("falha ao enviar a mensagem %s: %v", raw, err)
	}
}

// sendTyping envia um evento de typing para o canal informado.
func sendTyping(t *testing.T, conn *ws.Conn, channelID string) {
	t.Helper()
	sendRaw(t, conn, fmt.Sprintf(`{"type":"typing","channel_id":%q}`, channelID))
}

// assertTyping valida o payload de um evento typing.
func assertTyping(t *testing.T, event wsEvent, channelID, userID string) {
	t.Helper()
	if event.Type != string(EventTypeTyping) {
		t.Fatalf("esperava evento typing, obtive %q", event.Type)
	}
	if event.ChannelID != channelID {
		t.Errorf("channel_id inesperado: %q", event.ChannelID)
	}
	if event.UserID != userID {
		t.Errorf("user_id inesperado: %q", event.UserID)
	}
	if !event.IsTyping {
		t.Error("is_typing deveria ser true")
	}
}

// --- helpers de banco (mesmo padrão dos testes de services) ---

func testCtx() context.Context {
	return context.Background()
}

func newTestUser(t *testing.T) models.User {
	t.Helper()
	user, err := services.Register(testCtx(), newRandomUsername(), newRandomPassword(), newRandomIP())
	if err != nil {
		t.Fatalf("falha ao criar usuário de teste: %v", err)
	}
	return user
}

// removeAllServersTest limpa todo o estado com escopo de servidor (incluindo
// a tabela servers) para isolar os testes que dependem do estado do servidor
// do backend (1 backend = 1 servidor).
func removeAllServersTest(t *testing.T) {
	t.Helper()
	for _, query := range []string{
		"DELETE FROM user_roles",
		"DELETE FROM roles",
		"DELETE FROM attachment_thumbnails",
		"DELETE FROM attachments",
		"DELETE FROM messages",
		"DELETE FROM user_channel_state",
		"DELETE FROM channels",
		"DELETE FROM emojis",
		"DELETE FROM servers",
	} {
		if _, err := storage.GetDB().ExecContext(testCtx(), query); err != nil {
			t.Fatalf("falha ao limpar o estado do servidor: %v", err)
		}
	}
}

// newTestServerChannel cria um servidor (com o dono informado) e um canal nele.
func newTestServerChannel(t *testing.T, ownerID *string) (models.Server, models.ChannelSummary) {
	t.Helper()
	removeAllServersTest(t)
	server, err := services.CreateServer(testCtx(), "server_"+randHex(8), ownerID)
	if err != nil {
		t.Fatalf("falha ao criar servidor de teste: %v", err)
	}
	actorID := ""
	if ownerID != nil {
		actorID = *ownerID
	}
	channel, err := services.CreateChannel(testCtx(), actorID, "chan_"+randHex(8), "text", "")
	if err != nil {
		t.Fatalf("falha ao criar canal de teste: %v", err)
	}
	return server, channel
}

// grantChannelReadPermission cria uma role com read_channel no canal e a
// atribui ao usuário (mesmo padrão dos testes de services).
func grantChannelReadPermission(t *testing.T, server models.Server, channel models.ChannelSummary, user models.User) {
	t.Helper()
	role, err := storage.CreateRole(testCtx(), "role_"+randHex(8), nil, models.RolePermissions{})
	if err != nil {
		t.Fatalf("falha ao criar role de teste: %v", err)
	}
	actorID := ""
	if server.OwnerID != nil {
		actorID = *server.OwnerID
	}
	if _, err := services.UpdateChannelPermissions(testCtx(), actorID, channel.ID, role.ID, models.ChannelPermission{ReadChannel: true}); err != nil {
		t.Fatalf("falha ao definir a permissão de leitura no canal: %v", err)
	}
	if _, err := storage.AssignUserRole(testCtx(), user.ID, role.ID); err != nil {
		t.Fatalf("falha ao atribuir a role ao usuário: %v", err)
	}
}

// --- helpers de banco temporário (mesmo padrão dos demais pacotes de teste) ---

// testDatabaseURL resolve a DSN base: TEST_DATABASE_URL > DATABASE_URL > padrão do docker-compose.
func testDatabaseURL() string {
	for _, key := range []string{"TEST_DATABASE_URL", "DATABASE_URL"} {
		if value := os.Getenv(key); value != "" {
			return value
		}
	}
	return defaultDatabaseURL
}

func ping(db *sql.DB) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return db.PingContext(ctx)
}

// createTempDatabase cria um banco isolado para os testes, evitando poluir os dados de desenvolvimento.
func createTempDatabase(db *sql.DB) (string, error) {
	name := "papo_test_websocket_" + randHex(6)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		return "", err
	}
	return name, nil
}

func dropTempDatabase(db *sql.DB, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, `DROP DATABASE "`+name+`"`); err != nil {
		fmt.Printf("aviso: falha ao remover banco temporário %s: %v\n", name, err)
	}
}

// removeOldTempDatabases limpa bancos deixados por execuções anteriores interrompidas.
func removeOldTempDatabases(db *sql.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rows, err := db.QueryContext(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'papo\_test\_websocket\_%'`)
	if err != nil {
		fmt.Printf("falha ao remover banco temporário antigo: %v", err)
		return
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			fmt.Printf("falha ao remover banco temporário antigo: %v", err)
			return
		}
		names = append(names, name)
	}

	if err := rows.Err(); err != nil {
		fmt.Printf("falha ao remover banco temporário antigo: %v", err)
		return
	}

	for _, name := range names {
		if _, err := db.ExecContext(ctx, `DROP DATABASE "`+name+`"`); err != nil {
			fmt.Printf("falha ao remover banco temporário antigo %s: %v\n", name, err)
		}
	}
}

// withDatabase substitui o nome do banco na DSN.
func withDatabase(rawURL, name string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}

// applyMigrations aplica a seção Up de cada migration do projeto, na ordem dos arquivos.
func applyMigrations(db *sql.DB) error {
	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.sql"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("nenhum arquivo de migration encontrado em %s", migrationsDir)
	}
	sort.Strings(files)

	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if _, err := db.Exec(gooseUpSection(string(content))); err != nil {
			return fmt.Errorf("falha ao aplicar migration %s: %w", file, err)
		}
	}
	return nil
}

// gooseUpSection retorna apenas a seção Up do arquivo goose.
func gooseUpSection(sqlText string) string {
	if idx := strings.Index(sqlText, "-- +goose Down"); idx >= 0 {
		sqlText = sqlText[:idx]
	}
	return sqlText
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newRandomUsername() string {
	return "usr" + randHex(4)
}

func newRandomPassword() string {
	return "Pw!" + randHex(4)
}

func newRandomIP() string {
	return fmt.Sprintf("10.0.%d.%d", randInt(1, 254), randInt(1, 254))
}

func randInt(min, max int) int {
	if min > max {
		min, max = max, min
	}

	n, err := rand.Int(rand.Reader, big.NewInt(int64(max-min+1)))
	if err != nil {
		panic(err)
	}

	return int(n.Int64()) + min
}

// randUUID gera um UUID v4 válido para simular um ID inexistente.
func randUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// --- testes ---

func TestEventTypeIsInbound(t *testing.T) {
	cases := []struct {
		name      string
		eventType EventType
		inbound   bool
	}{
		{"typing", EventTypeTyping, true},
		{"heartbeat", EventTypeHeartbeat, true},
		{"message", EventTypeMessage, false},
		{"avatar_update", EventTypeAvatarUpdate, false},
		{"message_edit", EventTypeMessageEdit, false},
		{"message_delete", EventTypeMessageDelete, false},
		{"message_pin", EventTypeMessagePin, false},
		{"channel_create", EventTypeChannelCreate, false},
		{"channel_update", EventTypeChannelUpdate, false},
		{"channel_delete", EventTypeChannelDelete, false},
		{"presence_update", EventTypePresenceUpdate, false},
		{"presence_sync", EventTypePresenceSync, false},
		{"user_join", EventTypeUserJoin, false},
		{"emoji_created", EventTypeEmojiCreated, false},
		{"role_add", EventTypeRoleAdd, false},
		{"role_remove", EventTypeRoleRemove, false},
		{"heartbeat_ack", EventTypeHeartbeatAck, false},
		{"error", EventTypeError, false},
		{"vazio", EventType(""), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.eventType.IsInbound(); got != tc.inbound {
				t.Errorf("IsInbound() de %q = %v, esperado %v", tc.name, got, tc.inbound)
			}
		})
	}
}

func TestPresenceStore(t *testing.T) {
	t.Run("transições online/offline", func(t *testing.T) {
		p := NewPresenceStore()

		if !p.AddConnection("user_a", nil, nil, nil, nil) {
			t.Error("a primeira conexão deveria transicionar para online")
		}
		if p.AddConnection("user_a", nil, nil, nil, nil) {
			t.Error("a segunda conexão do mesmo usuário não deveria transicionar")
		}
		if p.RemoveConnection("user_a") {
			t.Error("removendo 1 de 2 conexões, o usuário não deveria ficar offline")
		}
		if !p.RemoveConnection("user_a") {
			t.Error("a última conexão deveria transicionar para offline")
		}
		if p.RemoveConnection("user_a") {
			t.Error("remover a conexão de um usuário desconhecido não deveria transicionar")
		}
	})

	t.Run("mensagem de status", func(t *testing.T) {
		p := NewPresenceStore()
		oi := "oi"

		if p.SetStatusMessage("user_a", &oi) {
			t.Error("SetStatusMessage em usuário offline deveria retornar false")
		}
		if got := p.StatusMessage("user_a"); got != nil {
			t.Errorf("StatusMessage de usuário offline deveria ser nil, obtive %v", got)
		}

		p.AddConnection("user_a", &oi, nil, nil, nil)
		if got := p.StatusMessage("user_a"); got == nil || *got != "oi" {
			t.Errorf("StatusMessage deveria ser a mensagem da primeira conexão, obtive %v", got)
		}

		if !p.SetStatusMessage("user_a", nil) {
			t.Error("SetStatusMessage em usuário online deveria retornar true")
		}
		if got := p.StatusMessage("user_a"); got != nil {
			t.Errorf("StatusMessage deveria ter sido limpa, obtive %v", got)
		}
	})

	t.Run("nickname", func(t *testing.T) {
		p := NewPresenceStore()
		nick := "nick"

		if p.SetNickname("user_a", &nick) {
			t.Error("SetNickname em usuário offline deveria retornar false")
		}
		if got := p.Nickname("user_a"); got != nil {
			t.Errorf("Nickname de usuário offline deveria ser nil, obtive %v", got)
		}

		p.AddConnection("user_a", nil, nil, &nick, nil)
		if got := p.Nickname("user_a"); got == nil || *got != "nick" {
			t.Errorf("Nickname deveria ser o nickname da primeira conexão, obtive %v", got)
		}

		// A segunda conexão não sobrescreve o nickname da entrada.
		outro := "outro"
		if p.AddConnection("user_a", nil, nil, &outro, nil) {
			t.Error("a segunda conexão do mesmo usuário não deveria transicionar")
		}
		if got := p.Nickname("user_a"); got == nil || *got != "nick" {
			t.Errorf("a segunda conexão não deveria alterar o nickname, obtive %v", got)
		}

		if !p.SetNickname("user_a", nil) {
			t.Error("SetNickname em usuário online deveria retornar true")
		}
		if got := p.Nickname("user_a"); got != nil {
			t.Errorf("Nickname deveria ter sido limpo, obtive %v", got)
		}
	})

	t.Run("typing", func(t *testing.T) {
		p := NewPresenceStore()
		tp := "typing"

		if p.SetTyping("user_a", &tp) {
			t.Error("SetTyping em usuário offline deveria retornar false")
		}
		if got := p.Typing("user_a"); got != nil {
			t.Errorf("Typing de usuário offline deveria ser nil, obtive %v", got)
		}

		p.AddConnection("user_a", nil, &tp, nil, nil)
		if got := p.Typing("user_a"); got == nil || *got != "typing" {
			t.Errorf("Typing deveria ser o typing da primeira conexão, obtive %v", got)
		}

		// A segunda conexão não sobrescreve o typing da entrada.
		outro := "outro"
		if p.AddConnection("user_a", nil, &outro, nil, nil) {
			t.Error("a segunda conexão do mesmo usuário não deveria transicionar")
		}
		if got := p.Typing("user_a"); got == nil || *got != "typing" {
			t.Errorf("a segunda conexão não deveria alterar o typing, obtive %v", got)
		}

		if !p.SetTyping("user_a", nil) {
			t.Error("SetTyping em usuário online deveria retornar true")
		}
		if got := p.Typing("user_a"); got != nil {
			t.Errorf("Typing deveria ter sido limpo, obtive %v", got)
		}
	})

	t.Run("OnlineMembers ordenado por user_id", func(t *testing.T) {
		p := NewPresenceStore()
		z := "status zeta"
		p.AddConnection("zeta", &z, nil, nil, nil)
		p.AddConnection("alpha", nil, nil, nil, nil)

		members := p.OnlineMembers()
		if len(members) != 2 {
			t.Fatalf("esperava 2 membros online, obtive %d", len(members))
		}
		if members[0].UserID != "alpha" || members[1].UserID != "zeta" {
			t.Errorf("membros deveriam estar ordenados por user_id: %+v", members)
		}
		for _, member := range members {
			if member.Status != StatusOnline {
				t.Errorf("membro online deveria ter status online: %+v", member)
			}
		}
		if members[1].StatusMessage == nil || *members[1].StatusMessage != "status zeta" {
			t.Errorf("StatusMessage do zeta inesperada: %v", members[1].StatusMessage)
		}

		p.RemoveConnection("alpha")
		p.RemoveConnection("zeta")
		if got := p.OnlineMembers(); len(got) != 0 {
			t.Errorf("esperava lista vazia após todos saírem, obtive %d membros", len(got))
		}
	})
}

func TestPresenceStorePersistedStatus(t *testing.T) {
	t.Run("status efetivo", func(t *testing.T) {
		p := NewPresenceStore()

		if got := p.EffectiveStatus("user_a"); got != StatusOffline {
			t.Errorf("usuário desconhecido deveria estar offline, obtive %q", got)
		}

		p.AddConnection("user_a", nil, nil, nil, nil)
		if got := p.EffectiveStatus("user_a"); got != StatusOnline {
			t.Errorf("usuário online sem status persistido deveria ser online, obtive %q", got)
		}

		away := StatusAway
		if !p.SetPersistedStatus("user_a", &away) {
			t.Error("SetPersistedStatus em usuário online deveria retornar true")
		}
		if got := p.EffectiveStatus("user_a"); got != StatusAway {
			t.Errorf("usuário com status persistido away deveria ser away, obtive %q", got)
		}

		busy := StatusBusy
		p.SetPersistedStatus("user_a", &busy)
		if got := p.EffectiveStatus("user_a"); got != StatusBusy {
			t.Errorf("usuário com status persistido busy deveria ser busy, obtive %q", got)
		}

		if !p.SetPersistedStatus("user_a", nil) {
			t.Error("SetPersistedStatus nil em usuário online deveria retornar true")
		}
		if got := p.EffectiveStatus("user_a"); got != StatusOnline {
			t.Errorf("removido o status persistido, o usuário deveria voltar a online, obtive %q", got)
		}

		p.RemoveConnection("user_a")
		if got := p.EffectiveStatus("user_a"); got != StatusOffline {
			t.Errorf("sem conexões o usuário deveria estar offline (status persistido não vale offline), obtive %q", got)
		}
	})

	t.Run("SetPersistedStatus offline retorna false", func(t *testing.T) {
		p := NewPresenceStore()
		away := StatusAway
		if p.SetPersistedStatus("user_a", &away) {
			t.Error("SetPersistedStatus em usuário offline deveria retornar false")
		}
	})

	t.Run("persistido na primeira conexão", func(t *testing.T) {
		p := NewPresenceStore()
		away := StatusAway
		p.AddConnection("user_a", nil, nil, nil, &away)
		if got := p.EffectiveStatus("user_a"); got != StatusAway {
			t.Errorf("a primeira conexão deveria carregar o status persistido, obtive %q", got)
		}

		// a segunda conexão não sobrescreve o status persistido da entrada
		busy := StatusBusy
		p.AddConnection("user_a", nil, nil, nil, &busy)
		if got := p.EffectiveStatus("user_a"); got != StatusAway {
			t.Errorf("a segunda conexão não deveria alterar o status persistido, obtive %q", got)
		}
	})

	t.Run("OnlineMembers expõe o status persistido", func(t *testing.T) {
		p := NewPresenceStore()
		away := StatusAway
		p.AddConnection("away_user", nil, nil, nil, &away)
		p.AddConnection("online_user", nil, nil, nil, nil)

		members := p.OnlineMembers()
		if len(members) != 2 {
			t.Fatalf("esperava 2 membros online, obtive %d", len(members))
		}
		byID := make(map[string]PresenceMember, len(members))
		for _, m := range members {
			byID[m.UserID] = m
		}
		if byID["away_user"].Status != StatusAway {
			t.Errorf("membro com status persistido deveria aparecer como away: %+v", byID["away_user"])
		}
		if byID["online_user"].Status != StatusOnline {
			t.Errorf("membro sem status persistido deveria aparecer como online: %+v", byID["online_user"])
		}
	})
}

func TestHubDisconnectUserClosesOnlyTargetUser(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connB := env.dial(t, "user_b")
	readEvent(t, connB) // presence_sync de B

	connA1 := env.dial(t, "user_a")
	readEvent(t, connA1) // presence_sync de A
	readEvent(t, connB)  // presence_update online de A

	connA2 := env.dial(t, "user_a")
	readEvent(t, connA2) // presence_sync da segunda conexão de A

	if got := hub.DisconnectUser("user_a"); got != 2 {
		t.Fatalf("DisconnectUser deveria fechar 2 conexões, fechou %d", got)
	}

	for i, conn := range []*ws.Conn{connA1, connA2} {
		conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatalf("conexão %d do usuário alvo deveria ter sido encerrada", i+1)
		}
	}

	offline := readEvent(t, connB)
	if offline.Type != string(EventTypePresenceUpdate) || offline.UserID != "user_a" || offline.Status != StatusOffline {
		t.Fatalf("esperava presence_update offline de user_a, obtive %+v", offline)
	}

	hub.SendToUser("user_b", map[string]string{"type": "probe"})
	probe := readEvent(t, connB)
	if probe.Type != "probe" {
		t.Fatalf("conexão de outro usuário não deveria ser encerrada, obtive %+v", probe)
	}
}

func TestHubPresenceSyncPersistedStatus(t *testing.T) {
	away := StatusAway
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, map[string]*wsTestUser{
		"user_a": {persistedStatus: &away},
	})

	connA := env.dial(t, "user_a")
	event := readEvent(t, connA)
	if event.Type != string(EventTypePresenceSync) {
		t.Fatalf("esperava presence_sync ao conectar, obtive %q", event.Type)
	}
	if len(event.Members) != 1 || event.Members[0].UserID != "user_a" {
		t.Fatalf("presence_sync inesperado: %+v", event.Members)
	}
	if event.Members[0].Status != StatusAway {
		t.Errorf("membro com status persistido deveria aparecer como away, obtive %q", event.Members[0].Status)
	}

	// outro usuário vê o user_a como away
	connB := env.dial(t, "user_b")
	event = readEvent(t, connB)
	if len(event.Members) != 2 {
		t.Fatalf("presence_sync do user_b deveria conter 2 membros, obtive %d", len(event.Members))
	}
	for _, member := range event.Members {
		if member.UserID == "user_a" && member.Status != StatusAway {
			t.Errorf("user_a deveria aparecer como away para os demais, obtive %q", member.Status)
		}
		if member.UserID == "user_b" && member.Status != StatusOnline {
			t.Errorf("user_b deveria aparecer como online, obtive %q", member.Status)
		}
	}
}

func TestHubUpdatePersistedStatus(t *testing.T) {
	hub := newWSHub(t)
	typing := "typing de a"
	env := newWSTestServer(t, hub, map[string]*wsTestUser{"user_a": {typing: &typing}})

	connA := env.dial(t, "user_a")
	readEvent(t, connA) // presence_sync

	connB := env.dial(t, "user_b")
	readEvent(t, connB) // presence_sync
	readEvent(t, connA) // presence_update user_b online

	away := StatusAway
	if !hub.UpdatePersistedStatus("user_a", &away) {
		t.Fatal("UpdatePersistedStatus em usuário online deveria retornar true")
	}
	event := readEvent(t, connB)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusAway {
		t.Errorf("esperava presence_update away do user_a, obtive %+v", event)
	}
	if event.Typing == nil || *event.Typing != typing {
		t.Errorf("typing inesperado no presence_update: %v", event.Typing)
	}

	// nil remove o status persistido: volta a online
	if !hub.UpdatePersistedStatus("user_a", nil) {
		t.Fatal("UpdatePersistedStatus nil em usuário online deveria retornar true")
	}
	event = readEvent(t, connB)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusOnline {
		t.Errorf("esperava presence_update online do user_a, obtive %+v", event)
	}

	// usuário offline: nada a atualizar (o valor persistido vale na próxima conexão)
	busy := StatusBusy
	if hub.UpdatePersistedStatus("user_c", &busy) {
		t.Error("UpdatePersistedStatus em usuário offline deveria retornar false")
	}
}

func TestHubPresenceSyncOnConnect(t *testing.T) {
	status := "status de teste"
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, map[string]*wsTestUser{"user_a": {statusMessage: &status}})

	conn := env.dial(t, "user_a")
	event := readEvent(t, conn)
	if event.Type != string(EventTypePresenceSync) {
		t.Fatalf("esperava presence_sync ao conectar, obtive %q", event.Type)
	}
	if len(event.Members) != 1 {
		t.Fatalf("esperava 1 membro online, obtive %d", len(event.Members))
	}
	member := event.Members[0]
	if member.UserID != "user_a" || member.Status != StatusOnline {
		t.Errorf("membro inesperado no presence_sync: %+v", member)
	}
	if member.StatusMessage == nil || *member.StatusMessage != status {
		t.Errorf("status_message inesperado no presence_sync: %v", member.StatusMessage)
	}
}

func TestHubPresenceUpdateOnJoinAndLeave(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA) // presence_sync

	connB := env.dial(t, "user_b")
	if event := readEvent(t, connB); len(event.Members) != 2 {
		t.Fatalf("presence_sync do user_b deveria conter 2 membros, obtive %d", len(event.Members))
	}

	// user_a é notificado da entrada do user_b.
	event := readEvent(t, connA)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOnline {
		t.Errorf("esperava presence_update online do user_b, obtive %+v", event)
	}

	// user_b sai: user_a é notificado do offline.
	connB.Close()
	event = readEvent(t, connA)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOffline {
		t.Errorf("esperava presence_update offline do user_b, obtive %+v", event)
	}
}

func TestHubMultipleConnectionsSameUser(t *testing.T) {
	status := "status original"
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, map[string]*wsTestUser{"user_a": {statusMessage: &status}})

	connB := env.dial(t, "user_b")
	readEvent(t, connB) // presence_sync

	connA1 := env.dial(t, "user_a")
	readEvent(t, connA1) // presence_sync
	readEvent(t, connB)  // presence_update user_a online

	// Segunda conexão do mesmo usuário: sem transição de presença.
	// A 1ª conexão (que não será lida novamente) observa as janelas sem
	// evento; a 2ª recebe apenas o presence_sync.
	connA2 := env.dial(t, "user_a")
	event := readEvent(t, connA2)
	if len(event.Members) != 2 {
		t.Fatalf("presence_sync da 2ª conexão deveria conter 2 membros, obtive %d", len(event.Members))
	}
	for _, member := range event.Members {
		if member.UserID == "user_a" && (member.StatusMessage == nil || *member.StatusMessage != status) {
			t.Errorf("a 2ª conexão deveria manter o status da 1ª, obtive %v", member.StatusMessage)
		}
	}
	expectNoEvent(t, connA1, wsNoEventTimeout) // nenhum presence_update online

	// Encerrar a 2ª conexão não tira o usuário do ar.
	connA2.Close()
	expectNoEvent(t, connA1, wsNoEventTimeout) // nenhum presence_update offline

	// Encerrar a última conexão notifica offline.
	connA1.Close()
	event = readEvent(t, connB)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusOffline {
		t.Errorf("esperava presence_update offline do user_a, obtive %+v", event)
	}
}


func TestHubAutomaticAwayIsEphemeralAndActivityRestoresOnline(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	observer := env.dial(t, "user_b")
	readEvent(t, observer) // presence_sync

	connA := env.dial(t, "user_a")
	readEvent(t, connA)   // presence_sync
	readEvent(t, observer) // user_a online

	clientA := env.clientAt(t, 1)
	now := time.Now()
	setClientLastActivity(clientA, now.Add(-autoAwayAfter-time.Second))

	hub.updateAutoAwayUsers(now)
	for name, conn := range map[string]*ws.Conn{"observer": observer, "self": connA} {
		event := readEvent(t, conn)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusAway {
			t.Fatalf("%s: esperava away automático, obtive %+v", name, event)
		}
	}
	if !hub.presence.IsAutoAway("user_a") {
		t.Fatal("away automático deve ficar apenas no presence store")
	}

	sendRaw(t, connA, `{"type":"presence_activity"}`)
	for name, conn := range map[string]*ws.Conn{"observer": observer, "self": connA} {
		event := readEvent(t, conn)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusOnline {
			t.Fatalf("%s: atividade deveria restaurar online, obtive %+v", name, event)
		}
	}
	if hub.presence.IsAutoAway("user_a") {
		t.Fatal("atividade deve limpar o away automático")
	}
}

func TestHubAutomaticAwayUsesMostRecentConnectionActivity(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	observer := env.dial(t, "observer")
	readEvent(t, observer)

	connA1 := env.dial(t, "user_a")
	readEvent(t, connA1)
	readEvent(t, observer) // primeira conexão torna user_a online

	connA2 := env.dial(t, "user_a")
	readEvent(t, connA2) // somente presence_sync

	now := time.Now()
	clientA1 := env.clientAt(t, 1)
	clientA2 := env.clientAt(t, 2)
	setClientLastActivity(clientA1, now.Add(-autoAwayAfter-time.Minute))
	setClientLastActivity(clientA2, now)

	hub.updateAutoAwayUsers(now)
	if got := hub.presence.EffectiveStatus("user_a"); got != StatusOnline {
		t.Fatalf("uma aba ativa deve manter o usuário online, obtive %q", got)
	}

	setClientLastActivity(clientA2, now.Add(-autoAwayAfter-time.Second))
	hub.updateAutoAwayUsers(now)
	if got := hub.presence.EffectiveStatus("user_a"); got != StatusAway {
		t.Fatalf("todas as conexões inativas devem resultar em away, obtive %q", got)
	}
	event := readEvent(t, observer)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusAway {
		t.Fatalf("esperava broadcast away do user_a, obtive %+v", event)
	}
}

func TestHubNewConnectionClearsAutomaticAway(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	observer := env.dial(t, "observer")
	readEvent(t, observer)

	connA1 := env.dial(t, "user_a")
	readEvent(t, connA1)
	readEvent(t, observer)

	clientA1 := env.clientAt(t, 1)
	now := time.Now()
	setClientLastActivity(clientA1, now.Add(-autoAwayAfter-time.Second))
	hub.updateAutoAwayUsers(now)
	readEvent(t, connA1)
	readEvent(t, observer)

	connA2 := env.dial(t, "user_a")
	readEvent(t, connA2) // presence_sync já deve refletir online
	if got := hub.presence.EffectiveStatus("user_a"); got != StatusOnline {
		t.Fatalf("nova conexão deve limpar auto-away, obtive %q", got)
	}
	event := readEvent(t, observer)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_a" || event.Status != StatusOnline {
		t.Fatalf("esperava broadcast online ao reconectar, obtive %+v", event)
	}
}

func TestHubBroadcast(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA)
	connB := env.dial(t, "user_b")
	readEvent(t, connB)
	readEvent(t, connA) // presence_update user_b online

	hub.Broadcast(MessageOutbound{
		Type:      EventTypeMessage,
		ID:        "msg_1",
		ChannelID: "chan_1",
		AuthorID:  "user_a",
		Content:   "olá",
		CreatedAt: time.Now().UTC(),
	})

	for name, conn := range map[string]*ws.Conn{"user_a": connA, "user_b": connB} {
		t.Run(name, func(t *testing.T) {
			event := readEvent(t, conn)
			if event.Type != string(EventTypeMessage) {
				t.Fatalf("esperava evento message, obtive %q", event.Type)
			}
			if event.ID != "msg_1" || event.ChannelID != "chan_1" || event.AuthorID != "user_a" || event.Content != "olá" {
				t.Errorf("payload inesperado: %+v", event)
			}
		})
	}
}

func TestHubBroadcastToUsers(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA)
	connB := env.dial(t, "user_b")
	readEvent(t, connB)
	readEvent(t, connA) // presence_update user_b online

	hub.BroadcastToUsers(MessageOutbound{
		Type:      EventTypeMessage,
		ID:        "msg_1",
		ChannelID: "chan_1",
		AuthorID:  "user_a",
		Content:   "só para o user_a",
		CreatedAt: time.Now().UTC(),
	}, map[string]bool{"user_a": true})

	event := readEvent(t, connA)
	if event.Type != string(EventTypeMessage) || event.ID != "msg_1" {
		t.Fatalf("user_a deveria receber o evento, obtive %+v", event)
	}

	// user_b não está no conjunto autorizado: nenhum evento.
	expectNoEvent(t, connB, wsNoEventTimeout)
}

func TestHubBroadcastAvatarUpdate(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA)
	connB := env.dial(t, "user_b")
	readEvent(t, connB)
	readEvent(t, connA) // presence_update user_b online

	// avatar_update é global: todos os clientes conectados recebem.
	hub.Broadcast(AvatarUpdateOutbound{
		Type:   EventTypeAvatarUpdate,
		UserID: "user_a",
	})

	for name, conn := range map[string]*ws.Conn{"user_a": connA, "user_b": connB} {
		t.Run(name, func(t *testing.T) {
			event := readEvent(t, conn)
			if event.Type != string(EventTypeAvatarUpdate) {
				t.Fatalf("esperava evento avatar_update, obtive %q", event.Type)
			}
			if event.UserID != "user_a" {
				t.Errorf("user_id inesperado: %q", event.UserID)
			}
		})
	}
}

func TestHubUpdateStatusMessage(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA)
	connB := env.dial(t, "user_b")
	readEvent(t, connB)
	readEvent(t, connA) // presence_update user_b online

	newStatus := "novo status"
	newTyping := "novo typing"
	if !hub.UpdateStatusMessage("user_b", &newStatus, nil, &newTyping) {
		t.Fatal("UpdateStatusMessage em usuário online deveria retornar true")
	}
	event := readEvent(t, connA)
	if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOnline {
		t.Fatalf("esperava presence_update do user_b, obtive %+v", event)
	}
	if event.StatusMessage == nil || *event.StatusMessage != newStatus {
		t.Errorf("status_message inesperado: %v", event.StatusMessage)
	}
	if event.Typing == nil || *event.Typing != newTyping {
		t.Errorf("typing inesperado: %v", event.Typing)
	}

	if hub.UpdateStatusMessage("user_offline", &newStatus, nil, nil) {
		t.Error("UpdateStatusMessage em usuário offline deveria retornar false")
	}
	expectNoEvent(t, connA, wsNoEventTimeout)
}

func TestHubPresenceUpdateWithNickname(t *testing.T) {
	t.Run("nickname na transição e na atualização", func(t *testing.T) {
		hub := newWSHub(t)
		nickB := "nick_b"
		statusB := "status de b"
		typingB := "typing de b"
		env := newWSTestServer(t, hub, map[string]*wsTestUser{"user_b": {statusMessage: &statusB, typing: &typingB, nickname: &nickB}})

		connA := env.dial(t, "user_a")
		readEvent(t, connA) // presence_sync

		// user_b conecta com nickname: user_a recebe presence_update com o nickname.
		connB := env.dial(t, "user_b")
		readEvent(t, connB) // presence_sync
		event := readEvent(t, connA)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOnline {
			t.Fatalf("esperava presence_update online do user_b, obtive %+v", event)
		}
		if event.StatusMessage == nil || *event.StatusMessage != statusB {
			t.Errorf("status_message inesperado: %v", event.StatusMessage)
		}
		if event.Nickname == nil || *event.Nickname != nickB {
			t.Errorf("nickname inesperado: %v", event.Nickname)
		}
		if event.Typing == nil || *event.Typing != typingB {
			t.Errorf("typing inesperado: %v", event.Typing)
		}

		// Atualização em runtime (PUT /users/:id): status, nickname e typing mudam juntos.
		newStatus := "novo status"
		newNick := "novo nick"
		newTyping := "novo typing"
		if !hub.UpdateStatusMessage("user_b", &newStatus, &newNick, &newTyping) {
			t.Fatal("UpdateStatusMessage em usuário online deveria retornar true")
		}
		event = readEvent(t, connA)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOnline {
			t.Fatalf("esperava presence_update do user_b, obtive %+v", event)
		}
		if event.StatusMessage == nil || *event.StatusMessage != newStatus {
			t.Errorf("status_message inesperado: %v", event.StatusMessage)
		}
		if event.Nickname == nil || *event.Nickname != newNick {
			t.Errorf("nickname inesperado: %v", event.Nickname)
		}
		if event.Typing == nil || *event.Typing != newTyping {
			t.Errorf("typing inesperado: %v", event.Typing)
		}

		// O evento offline carrega o último nickname conhecido.
		connB.Close()
		event = readEvent(t, connA)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOffline {
			t.Fatalf("esperava presence_update offline do user_b, obtive %+v", event)
		}
		if event.Nickname == nil || *event.Nickname != newNick {
			t.Errorf("o offline deveria carregar o último nickname, obtive %v", event.Nickname)
		}
		if event.StatusMessage != nil {
			t.Errorf("o offline não deveria carregar status_message, obtive %v", event.StatusMessage)
		}
		if event.Typing != nil {
			t.Errorf("o offline não deveria carregar typing, obtive %v", event.Typing)
		}

		// User_b está offline: nada a atualizar e nenhum evento.
		if hub.UpdateStatusMessage("user_b", &newStatus, &newNick, nil) {
			t.Error("UpdateStatusMessage em usuário offline deveria retornar false")
		}
		expectNoEvent(t, connA, wsNoEventTimeout)
	})

	t.Run("limpeza omite os campos", func(t *testing.T) {
		hub := newWSHub(t)
		nick := "nick"
		status := "status"
		env := newWSTestServer(t, hub, map[string]*wsTestUser{"user_b": {statusMessage: &status, nickname: &nick}})

		connA := env.dial(t, "user_a")
		readEvent(t, connA) // presence_sync
		connB := env.dial(t, "user_b")
		readEvent(t, connB) // presence_sync
		readEvent(t, connA) // presence_update user_b online

		if !hub.UpdateStatusMessage("user_b", nil, nil, nil) {
			t.Fatal("UpdateStatusMessage em usuário online deveria retornar true")
		}
		event := readEvent(t, connA)
		if event.Type != string(EventTypePresenceUpdate) || event.UserID != "user_b" || event.Status != StatusOnline {
			t.Fatalf("esperava presence_update do user_b, obtive %+v", event)
		}
		if event.StatusMessage != nil {
			t.Errorf("status_message deveria ter sido omitido, obtive %v", event.StatusMessage)
		}
		if event.Nickname != nil {
			t.Errorf("nickname deveria ter sido omitido, obtive %v", event.Nickname)
		}
		if event.Typing != nil {
			t.Errorf("typing deveria ter sido omitido, obtive %v", event.Typing)
		}
	})
}

func TestHubDisconnectAllClosesConnectionsAndKeepsHubRunning(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	conn := env.dial(t, "user_a")
	readEvent(t, conn)

	if got := hub.DisconnectAll(); got != 1 {
		t.Fatalf("DisconnectAll deveria fechar 1 conexão, fechou %d", got)
	}

	conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("a conexão deveria ter sido encerrada pelo DisconnectAll")
	}

	reconnected := env.dial(t, "user_b")
	if event := readEvent(t, reconnected); event.Type != string(EventTypePresenceSync) {
		t.Fatalf("o Hub deveria continuar aceitando conexões, obtive evento %q", event.Type)
	}
}

func TestHubShutdownClosesConnections(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	connA := env.dial(t, "user_a")
	readEvent(t, connA)
	connB := env.dial(t, "user_b")
	readEvent(t, connB)
	readEvent(t, connA) // presence_update user_b online

	hub.Shutdown()

	for name, conn := range map[string]*ws.Conn{"user_a": connA, "user_b": connB} {
		t.Run(name, func(t *testing.T) {
			// O desregistro de cada conexão dispara presence_update offline
			// para as demais antes do close frame: drena eventos até a
			// conexão ser encerrada.
			for {
				if err := conn.SetReadDeadline(time.Now().Add(wsReadTimeout)); err != nil {
					return // conexão já encerrada
				}
				_, _, err := conn.ReadMessage()
				if err != nil {
					if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
						t.Fatal("a conexão não foi encerrada pelo Shutdown")
					}
					return
				}
			}
		})
	}

	if clients := hub.Clients(); len(clients) != 0 {
		t.Errorf("esperava hub vazio após o Shutdown, obtive %d clientes", len(clients))
	}
}

func TestClientSendAndUnregister(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	conn := env.dial(t, "user_a")
	readEvent(t, conn) // presence_sync

	client := env.clientAt(t, 0)

	// Send enfileira e a WritePump entrega na conexão.
	if err := client.Send([]byte(`{"type":"custom_event"}`)); err != nil {
		t.Fatalf("Send em conexão ativa retornou erro: %v", err)
	}
	if event := readEvent(t, conn); event.Type != "custom_event" {
		t.Fatalf("esperava o evento enviado, obtive %q", event.Type)
	}

	// Unregister fecha o canal de envio quando o Hub processa: a WritePump
	// encerra a conexão em seguida. O envio no canal não garante o
	// processamento, então espera o encerramento ser observado pelo cliente
	// (que só acontece depois do fechamento do canal de envio).
	hub.Unregister(client)
	conn.SetReadDeadline(time.Now().Add(wsReadTimeout))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("a conexão deveria ter sido encerrada após o Unregister")
	}

	// Com o canal de envio fechado, Send retorna erro.
	if err := client.Send([]byte(`{"type":"depois"}`)); err == nil {
		t.Fatal("Send após o Unregister deveria retornar erro")
	}
}

func TestClientHandleInboundEvents(t *testing.T) {
	hub := newWSHub(t)
	env := newWSTestServer(t, hub, nil)

	conn := env.dial(t, "user_a")
	readEvent(t, conn) // presence_sync

	cases := []struct {
		name string
		raw  string
	}{
		{"json inválido", "isto não é json"},
		{"tipo ausente", `{"foo":"bar"}`},
		{"tipo outbound usado como inbound", `{"type":"message","id":"m1"}`},
		{"avatar_update usado como inbound", `{"type":"avatar_update","user_id":"u1"}`},
		{"emoji_created usado como inbound", `{"type":"emoji_created","emoji":{"id":"e1","name":"x","format":"PNG","created_by":null,"created_at":"2026-01-01T00:00:00Z"}}`},
		{"typing sem canal", `{"type":"typing"}`},
		{"typing com canal vazio", `{"type":"typing","channel_id":""}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sendRaw(t, conn, tc.raw)
			event := readEvent(t, conn)
			if event.Type != string(EventTypeError) {
				t.Fatalf("esperava evento error, obtive %q", event.Type)
			}
			if event.Message != "evento inválido" {
				t.Errorf("mensagem de erro inesperada: %q", event.Message)
			}
		})
	}

	t.Run("heartbeat responde com ack", func(t *testing.T) {
		sendRaw(t, conn, `{"type":"heartbeat"}`)
		if event := readEvent(t, conn); event.Type != string(EventTypeHeartbeatAck) {
			t.Errorf("esperava heartbeat_ack, obtive %q", event.Type)
		}
	})
}

func TestClientTyping(t *testing.T) {
	owner := newTestUser(t)
	alice := newTestUser(t)
	bob := newTestUser(t)

	t.Run("canal não encontrado", func(t *testing.T) {
		hub := newWSHub(t)
		env := newWSTestServer(t, hub, nil)

		conn := env.dial(t, alice.ID)
		readEvent(t, conn) // presence_sync

		sendTyping(t, conn, randUUID())
		event := readEvent(t, conn)
		if event.Type != string(EventTypeError) || event.Message != "canal não encontrado" {
			t.Errorf("esperava erro 'canal não encontrado', obtive %+v", event)
		}
	})

	t.Run("canal aberto", func(t *testing.T) {
		removeAllServersTest(t)
		_, channel := newTestServerChannel(t, &owner.ID)

		hub := newWSHub(t)
		env := newWSTestServer(t, hub, nil)

		connAlice := env.dial(t, alice.ID)
		readEvent(t, connAlice) // presence_sync
		connBob := env.dial(t, bob.ID)
		readEvent(t, connBob)   // presence_sync
		readEvent(t, connAlice) // presence_update user bob online

		sendTyping(t, connAlice, channel.ID)

		// Em canal aberto (sem roles) a leitura é livre: bob recebe o typing.
		assertTyping(t, readEvent(t, connBob), channel.ID, alice.ID)

		// O remetente também está no conjunto de leitores do canal.
		assertTyping(t, readEvent(t, connAlice), channel.ID, alice.ID)
	})

	t.Run("sem permissão", func(t *testing.T) {
		removeAllServersTest(t)
		server, channel := newTestServerChannel(t, &owner.ID)
		grantChannelReadPermission(t, server, channel, bob)

		hub := newWSHub(t)
		env := newWSTestServer(t, hub, nil)

		connAlice := env.dial(t, alice.ID)
		readEvent(t, connAlice) // presence_sync
		connBob := env.dial(t, bob.ID)
		readEvent(t, connBob)   // presence_sync
		readEvent(t, connAlice) // presence_update user bob online

		sendTyping(t, connAlice, channel.ID)

		event := readEvent(t, connAlice)
		if event.Type != string(EventTypeError) || event.Message != "sem permissão para o canal" {
			t.Errorf("esperava erro 'sem permissão para o canal', obtive %+v", event)
		}

		// O typing não autorizado não é distribuído.
		expectNoEvent(t, connBob, wsNoEventTimeout)
	})

	t.Run("leitura restrita", func(t *testing.T) {
		removeAllServersTest(t)
		server, channel := newTestServerChannel(t, &owner.ID)
		grantChannelReadPermission(t, server, channel, bob) // bob e o dono leem

		hub := newWSHub(t)
		env := newWSTestServer(t, hub, nil)

		connAlice := env.dial(t, alice.ID)
		readEvent(t, connAlice) // presence_sync
		connBob := env.dial(t, bob.ID)
		readEvent(t, connBob) // presence_sync
		connOwner := env.dial(t, owner.ID)
		readEvent(t, connOwner) // presence_sync
		readEvent(t, connAlice) // presence_update user bob online
		readEvent(t, connAlice) // presence_update user owner online
		readEvent(t, connBob)   // presence_update user owner online

		sendTyping(t, connBob, channel.ID)

		// Dono (permissão implícita) e remetente (role) recebem.
		assertTyping(t, readEvent(t, connOwner), channel.ID, bob.ID)
		assertTyping(t, readEvent(t, connBob), channel.ID, bob.ID)

		// alice não lê o canal: nenhum evento.
		expectNoEvent(t, connAlice, wsNoEventTimeout)
	})
}
