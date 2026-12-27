package webrtc

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"papo/internal/config"
)

// settle espera a fila de eventos da sala esvaziar. Sem isso, "nada foi enviado"
// só diria que ainda não foi.
func settle(t *testing.T, r *Room) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r.events.mu.Lock()
		busy := r.events.sending
		r.events.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a fila de eventos da sala não esvaziou")
		}
		time.Sleep(time.Millisecond)
	}
}

func settleAll(t *testing.T, m *Manager) {
	t.Helper()
	m.mu.RLock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()
	for _, r := range rooms {
		settle(t, r)
	}
}

// stallAudience prende a próxima consulta da audiência, como um banco lento, até
// release ser chamado. As seguintes respondem na hora.
func stallAudience(t *testing.T, m *Manager, r *Room) (release func()) {
	t.Helper()
	settle(t, r)
	stalled, once := make(chan struct{}), sync.Once{}
	next := m.signaler.VoiceAudience
	first := make(chan struct{}, 1)
	first <- struct{}{}
	m.signaler.VoiceAudience = func(channelID string) (map[string]bool, error) {
		select {
		case <-first:
			<-stalled
		default:
		}
		return next(channelID)
	}
	release = func() { once.Do(func() { close(stalled) }) }
	t.Cleanup(release)
	return release
}

// eventLog guarda, em ordem, tudo o que o manager enviou.
type eventLog struct {
	mu     sync.Mutex
	events []any
}

func (l *eventLog) add(event any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) take() []any {
	l.mu.Lock()
	defer l.mu.Unlock()
	events := l.events
	l.events = nil
	return events
}

// eventRoom monta uma sala com um participante, "u", e o registro do que é enviado.
func eventRoom(t *testing.T) (*Manager, *Room, *eventLog) {
	t.Helper()
	log := &eventLog{}
	m := testManager(t, &config.Config{
		VoiceVideoCodec:         "vp8",
		VoiceVideoSlots:         2,
		VoiceAudioSlots:         2,
		VoiceMaxRoomPeers:       10,
		VoiceMaxRoomsPerUser:    1,
		VoiceSignalRateLimit:    1e6,
		VoiceSignalRateBurst:    1e6,
		VoiceSubscribeRateLimit: 1e6,
		VoiceSubscribeRateBurst: 1e6,
		VoiceRoomCleanupGrace:   time.Hour,
	})
	m.signaler.SendToClient = func(_ string, event any) { log.add(event) }
	m.signaler.SendToUser = func(_ string, event any) { log.add(event) }
	m.signaler.BroadcastToUsers = func(_ map[string]bool, event any) { log.add(event) }
	m.signaler.VoiceAudience = func(string) (map[string]bool, error) { return map[string]bool{"u": true}, nil }
	if err := m.Join("ch", "u", "conn", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	room := m.getRoom("ch")
	t.Cleanup(m.Shutdown)
	t.Cleanup(func() { settle(t, room) })
	settle(t, room)
	log.take()
	return m, room, log
}

// Duas mudanças ao mesmo tempo, com a consulta da primeira lenta: a última notícia
// tem de ser o estado real. Era ela que chegava por último, e uma transmissão no ar
// aparecia como parada ("ouve mas não vê").
func TestLastStateSentIsTheRealOne(t *testing.T) {
	for _, order := range [][2]string{{"screen_audio", "screen"}, {"screen", "screen_audio"}} {
		t.Run(order[0]+" primeiro", func(t *testing.T) {
			m, room, log := eventRoom(t)
			peer := room.peer("u")
			release := stallAudience(t, m, room)

			var wg sync.WaitGroup
			wg.Go(func() { room.setPublishedKind(peer, order[0], true) })
			time.Sleep(50 * time.Millisecond)
			wg.Go(func() { room.setPublishedKind(peer, order[1], true) })
			time.Sleep(50 * time.Millisecond)
			release()
			wg.Wait()
			settle(t, room)

			events := log.take()
			last, ok := events[len(events)-1].(VoiceStateUpdate)
			if !ok || !last.ScreenSharing || !last.ScreenAudio {
				t.Fatalf("última notícia = %+v, esperado tela e som no ar", events[len(events)-1])
			}
		})
	}
}

// Uma câmera que desliga e liga durante uma consulta lenta conta as duas mudanças:
// quem assistia perdeu a assinatura na parada e só assina de novo se a vir.
func TestQuickStopAndStartIsNotHidden(t *testing.T) {
	m, room, log := eventRoom(t)
	peer := room.peer("u")
	room.setPublishedKind(peer, "video", true)
	release := stallAudience(t, m, room)
	log.take()

	room.setPublishedKind(peer, "video", false)
	room.setPublishedKind(peer, "video", true)
	release()
	settle(t, room)

	var cameras []bool
	for _, event := range log.take() {
		if state, ok := event.(VoiceStateUpdate); ok {
			cameras = append(cameras, state.CameraOn)
		}
	}
	if !slices.Equal(cameras, []bool{false, true}) {
		t.Fatalf("camera_on = %v, esperado [false true]", cameras)
	}
}

// Quem sai e volta logo não some para os outros: o voice_leave da entrada anterior
// vem antes de tudo o que conta a nova.
func TestRejoinIsToldAfterTheLeave(t *testing.T) {
	m, room, log := eventRoom(t)
	old := room.peer("u")
	release := stallAudience(t, m, room)

	left := make(chan struct{})
	go func() {
		defer close(left)
		room.removePeer(old)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := m.Join("ch", "u", "conn", ReceiveSlotsRequest{})
		if err == nil {
			break
		}
		if !errors.Is(err, ErrVoiceAlreadyInRoom) || time.Now().After(deadline) {
			t.Fatalf("Join: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	release()
	<-left
	settle(t, room)

	events := log.take()
	if len(events) != 3 {
		t.Fatalf("eventos = %+v, esperado voice_leave, voice_joined e voice_state_update", events)
	}
	leave, isLeave := events[0].(VoiceLeave)
	joined, isJoined := events[1].(VoiceJoined)
	_, isState := events[2].(VoiceStateUpdate)
	if !isLeave || !isJoined || !isState {
		t.Fatalf("eventos = %+v, esperado voice_leave, voice_joined e voice_state_update", events)
	}
	if leave.PeerID != old.id || joined.PeerID != room.peer("u").id || leave.PeerID == joined.PeerID {
		t.Fatalf("voice_leave de %q e voice_joined de %q, esperado %q e %q", leave.PeerID, joined.PeerID, old.id, room.peer("u").id)
	}
}

// Depois do voice_leave, uma track atrasada não põe quem saiu de volta na call.
func TestNothingIsToldAfterTheLeave(t *testing.T) {
	_, room, log := eventRoom(t)
	peer := room.peer("u")
	room.removePeer(peer)
	room.setPublishedKind(peer, "video", true)
	settle(t, room)
	events := log.take()
	if _, ok := events[len(events)-1].(VoiceLeave); !ok || len(events) != 1 {
		t.Fatalf("eventos = %+v, esperado só o voice_leave", events)
	}
}

// Um banco que falha adia o evento; não o descarta.
func TestAudienceFailureDelaysTheEvent(t *testing.T) {
	m, room, log := eventRoom(t)
	failures := 2
	m.signaler.VoiceAudience = func(string) (map[string]bool, error) {
		if failures > 0 {
			failures--
			return nil, errors.New("banco fora")
		}
		return map[string]bool{"u": true}, nil
	}
	room.setPublishedKind(room.peer("u"), "screen", true)
	settle(t, room)
	events := log.take()
	if len(events) != 1 || failures != 0 {
		t.Fatalf("eventos = %+v com %d falhas por vir, esperado um voice_state_update", events, failures)
	}
	if state, ok := events[0].(VoiceStateUpdate); !ok || !state.ScreenSharing {
		t.Fatalf("evento = %+v, esperado screen_sharing", events[0])
	}
}

// O hub chama ClientOffline na única goroutine que conecta e desconecta todos: um
// banco lento não pode prendê-la.
func TestDisconnectDoesNotWaitForTheDatabase(t *testing.T) {
	m, room, _ := eventRoom(t)
	defer stallAudience(t, m, room)()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.ClientOffline("u", "conn")
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a desconexão esperou a consulta da audiência")
	}
	if room.hasPeer("u") {
		t.Fatal("quem caiu continuou na sala")
	}
}

// Um cliente que manda o offer sem esperar o voice_joined não recebe a resposta
// antes dele.
func TestSignalingWaitsForVoiceJoined(t *testing.T) {
	m, room, log := eventRoom(t)
	// Sem permissão, "early" sairia da sala logo depois do voice_joined.
	m.signaler.VoiceAudience = func(string) (map[string]bool, error) {
		return map[string]bool{"u": true, "early": true}, nil
	}
	release := stallAudience(t, m, room)
	room.setMuted("u", false) // prende a fila
	if err := m.Join("ch", "early", "early-conn", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	answered := make(chan struct{})
	if err := room.peer("early").enqueue(func() error {
		log.add("resposta")
		close(answered)
		return nil
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	select {
	case <-answered:
		t.Fatal("o offer foi respondido antes do voice_joined")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("o offer não foi respondido depois do voice_joined")
	}
	settle(t, room)
	events := log.take()
	joined := slices.IndexFunc(events, func(event any) bool { _, ok := event.(VoiceJoined); return ok })
	if joined < 0 || joined > slices.Index(events, any("resposta")) {
		t.Fatalf("eventos = %+v, esperado voice_joined antes da resposta", events)
	}
}

// Só a conexão que não responde perde o lugar, e quem a substitui vê o voice_leave
// dela antes do próprio voice_joined.
func TestRejoinReplacesOnlyADeadConnection(t *testing.T) {
	m, room, log := eventRoom(t)
	alive := true
	var asked []string
	m.signaler.ClientAnswers = func(clientID string) bool {
		asked = append(asked, clientID)
		return alive
	}
	if err := m.Join("ch", "u", "conn", ReceiveSlotsRequest{}); !errors.Is(err, ErrVoiceAlreadyInRoom) || len(asked) != 0 {
		t.Fatalf("a própria conexão entrou de novo: %v (perguntou a %v)", err, asked)
	}
	if err := m.Join("ch", "u", "conn-2", ReceiveSlotsRequest{}); !errors.Is(err, ErrVoiceAlreadyInRoom) {
		t.Fatalf("Join com a outra conexão viva: %v", err)
	}
	if !slices.Equal(asked, []string{"conn"}) {
		t.Fatalf("perguntou a %v, esperado conn", asked)
	}

	alive = false
	old := room.peer("u")
	if err := m.Join("ch", "u", "conn-2", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join com a outra conexão morta: %v", err)
	}
	settle(t, room)
	events := log.take()
	leave, isLeave := events[0].(VoiceLeave)
	_, isJoined := events[1].(VoiceJoined)
	if !isLeave || leave.PeerID != old.id || !isJoined {
		t.Fatalf("eventos = %+v, esperado o voice_leave antigo e o voice_joined novo", events)
	}
	if !room.peer("u").ownsClient("conn-2") {
		t.Fatal("a conexão nova não ficou dona da call")
	}
}

// Com uma sala por usuário, a conexão morta em outro canal também não segura.
func TestDeadConnectionInAnotherChannelIsReplaced(t *testing.T) {
	m, room, _ := eventRoom(t)
	m.signaler.ClientAnswers = func(string) bool { return false }
	if err := m.Join("ch-2", "u", "conn-2", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	settle(t, m.getRoom("ch-2"))
	if room.hasPeer("u") {
		t.Fatal("o usuário ficou nas duas salas")
	}
}

// O voice_leave entra na fila antes de alguém poder entrar de novo na sala.
func TestLeaveIsQueuedBeforeAnyoneCanJoin(t *testing.T) {
	m, room, _ := eventRoom(t)
	room.events.mu.Lock() // removePeer para ao pôr o voice_leave na fila
	left := make(chan struct{})
	go func() {
		defer close(left)
		room.removePeer(room.peer("u"))
	}()
	for m.userRoomCount("u") != 0 {
		time.Sleep(time.Millisecond)
	}
	free := false
	for deadline := time.Now().Add(50 * time.Millisecond); time.Now().Before(deadline) && !free; {
		if free = room.mu.TryLock(); free {
			room.mu.Unlock()
		}
	}
	room.events.mu.Unlock()
	<-left
	if free {
		t.Fatal("a sala aceitava entradas antes de o voice_leave estar na fila")
	}
}

// Com o banco fora, a sala vazia fecha antes de o voice_leave sair. Quem volta entra
// numa sala nova, e o voice_leave antigo ainda vem antes da entrada nova.
func TestLeaveOfAClosedRoomComesBeforeTheNextOne(t *testing.T) {
	m, room, log := eventRoom(t)
	old := room.peer("u")
	m.cfg.VoiceRoomCleanupGrace = time.Millisecond
	release := stallAudience(t, m, room)
	room.removePeer(old)
	for deadline := time.Now().Add(5 * time.Second); m.getRoom("ch") != nil; {
		if time.Now().After(deadline) {
			t.Fatal("a sala vazia não fechou")
		}
		time.Sleep(time.Millisecond)
	}
	if err := m.Join("ch", "u", "conn", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	time.Sleep(20 * time.Millisecond) // uma fila própria da sala nova já teria enviado
	release()
	settle(t, m.getRoom("ch"))
	settle(t, room)

	events := log.take()
	leave, isLeave := events[0].(VoiceLeave)
	if !isLeave || leave.PeerID != old.id {
		t.Fatalf("primeiro evento = %+v, esperado o voice_leave da sala fechada", events[0])
	}
	if _, isJoined := events[1].(VoiceJoined); !isJoined {
		t.Fatalf("segundo evento = %+v, esperado o voice_joined", events[1])
	}
}

// Quem perde connect_voice enquanto a entrada espera a conexão antiga não fica.
func TestPermissionLostWhileJoiningEndsTheCall(t *testing.T) {
	m, room, log := eventRoom(t)
	m.signaler.ClientAnswers = func(string) bool {
		m.signaler.VoiceAudience = func(string) (map[string]bool, error) { return map[string]bool{}, nil }
		room.recheckAccess()
		settle(t, room)
		return false
	}
	if err := m.Join("ch", "u", "conn-2", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	settle(t, room)
	if room.hasPeer("u") {
		t.Fatal("quem perdeu a permissão ficou na call")
	}
	refusals := 0
	for _, event := range log.take() {
		if refused, ok := event.(VoiceError); ok && refused.Code == CodeVoiceForbidden {
			refusals++
		}
	}
	if refusals != 2 { // a conexão antiga e a nova
		t.Fatalf("%d avisos de voice-forbidden, esperado 2", refusals)
	}
}

// Sem resposta do banco ao encerrar, ninguém é tirado por falta de permissão.
func TestNobodyIsRemovedWithoutAnAnswer(t *testing.T) {
	m, room, _ := eventRoom(t)
	m.stopped.Store(true)
	defer m.stopped.Store(false)
	m.signaler.VoiceAudience = func(string) (map[string]bool, error) { return nil, errors.New("sem banco") }
	room.recheckAccess()
	settle(t, room)
	if !room.hasPeer("u") {
		t.Fatal("quem estava na call foi tirado sem o banco responder")
	}
}
