package webrtc

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"papo/internal/config"

	"github.com/pion/webrtc/v4"
)

// freeVideoSlots conta os slots de vídeo livres de um participante.
func freeVideoSlots(p *Peer) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	free := 0
	for _, s := range p.videoSlots {
		if s.owner == nil {
			free++
		}
	}
	return free
}

// Uma assinatura feita antes do primeiro offer não pode prender o slot a um
// publisher que saiu nesse meio-tempo.
func TestPendingSubscriptionDiesWithPublisher(t *testing.T) {
	kind := republishKinds()[1]
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("streamer")
	a.negotiate()
	waitForConnected(t, a.pc)
	kind.intent(h, a, true)
	pub := publish(t, a, kind)
	a.negotiate()
	pub.send(freshMarker)
	h.waitAnnounced(kind, a.userID, true)

	b := h.joinCurrent("viewer")
	if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	viewer := h.m.getRoom(h.channel).peer(b.userID)
	h.m.ClientOffline(a.userID, a.clientID)
	viewer.mu.Lock()
	pending := len(viewer.pendingVideoSubs)
	viewer.mu.Unlock()
	if pending != 0 {
		t.Fatal("a assinatura pendente sobreviveu à saída do publisher")
	}
	b.negotiate()

	deadline := time.Now().Add(5 * time.Second)
	for freeVideoSlots(viewer) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("o slot ficou preso ao publisher que saiu")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// O publisher sai entre a resolução da track e a ocupação do slot.
func TestSubscribeRacingPublisherLeave(t *testing.T) {
	kind := republishKinds()[1]
	h, a, b, _ := republishRoom(t, kind)
	room := h.m.getRoom(h.channel)
	pub, sub := room.peer(a.userID), room.peer(b.userID)

	// Fora da sala e com os slots já liberados, mas ainda não fechado: o meio
	// de removePeer.
	room.mu.Lock()
	delete(room.peers, a.userID)
	room.mu.Unlock()
	if err := sub.subscribeTrack(pub, kind.kind); !errors.Is(err, ErrVoiceNotFound) {
		t.Fatalf("subscribe durante a saída: %v, esperado ErrVoiceNotFound", err)
	}
	if freeVideoSlots(sub) != 1 {
		t.Fatal("o slot ficou preso ao publisher que está saindo")
	}

	track := pub.trackOfKind(kind.kind)
	pub.close()
	if pub.fanoutFor(kind.kind, track) != nil {
		t.Fatal("um peer fechado criou um reader novo")
	}
	if err := sub.subscribeTrack(pub, kind.kind); !errors.Is(err, ErrVoiceNotFound) {
		t.Fatalf("subscribe a um peer fechado: %v, esperado ErrVoiceNotFound", err)
	}
	if freeVideoSlots(sub) != 1 {
		t.Fatal("o slot ficou preso a um peer fechado")
	}
}

// slotRoom monta uma sala sem ticker com um assinante de um slot de vídeo e um de
// áudio, ainda não publicados.
func slotRoom(t *testing.T) (*Manager, *Room, *Peer) {
	t.Helper()
	m := testManager(t, nil)
	m.signaler.SendToClient = func(string, any) {}
	room := &Room{
		events: &eventQueue{},
		m:      m, channelID: "voice-channel", peers: make(map[string]*Peer), scores: make(map[string]float64),
		lastAudioActivity: make(map[string]time.Time), tickerStop: make(chan struct{}),
	}
	sub := newPeer(m, room, "sub", "sub-client")
	t.Cleanup(sub.close)
	room.peers["sub"] = sub
	return m, room, sub
}

// Quem saiu e entrou de novo é outro peer: o slot não pode ficar com o antigo, e
// quem cancela a assinatura cancela a do usuário, não a de uma entrada dele.
func TestSlotsFollowTheUserAcrossRejoins(t *testing.T) {
	m, room, sub := slotRoom(t)
	sub.publishSlots(newSlots{video: []*slot{{peer: sub, local: mustVideoTrack(t, "papo-video-0")}}})
	old := cameraPublisher(t, m, room, "user-a")
	defer old.close()
	if err := sub.assignSlot(old, "video"); err != nil {
		t.Fatalf("assignSlot: %v", err)
	}
	again := cameraPublisher(t, m, room, "user-a")
	defer again.close()

	sub.releaseSlot("user-a", "video")
	if freeVideoSlots(sub) != 1 {
		t.Fatal("track_unsubscribe não liberou o slot da entrada anterior")
	}
	if err := sub.assignSlot(old, "video"); !errors.Is(err, ErrVoiceNotFound) || freeVideoSlots(sub) != 1 {
		t.Fatalf("a entrada anterior ocupou o slot (%v)", err)
	}
}

// Uma assinatura cancelada antes do primeiro offer não ocupa slot.
func TestCancelledPendingSubscriptionTakesNoSlot(t *testing.T) {
	m, room, sub := slotRoom(t)
	pub := cameraPublisher(t, m, room, "user-a")
	defer pub.close()
	if err := sub.subscribeTrack(pub, "video"); err != nil {
		t.Fatalf("subscribeTrack: %v", err)
	}
	sub.releaseSlot(pub.userID, "video")
	sub.publishSlots(newSlots{video: []*slot{{peer: sub, local: mustVideoTrack(t, "papo-video-0")}}})
	if freeVideoSlots(sub) != 1 {
		t.Fatal("a assinatura cancelada ocupou o slot")
	}
}

// speakerIn acrescenta à sala alguém desmutado; track nil é microfone que ainda
// não chegou.
func speakerIn(t *testing.T, m *Manager, room *Room, userID string, track *webrtc.TrackRemote) *Peer {
	t.Helper()
	pub := newPeer(m, room, userID, userID+"-client")
	t.Cleanup(pub.close)
	pub.mu.Lock()
	pub.muted = false
	pub.audioMID = "0"
	pub.midRole["0"], pub.activeMidRole["0"] = roleAudio, roleAudio
	if track != nil {
		pub.setTestMicrophone(track)
	}
	pub.mu.Unlock()
	room.mu.Lock()
	room.peers[userID] = pub
	room.mu.Unlock()
	return pub
}

// setTestMicrophone troca a faixa do microfone como onIncomingTrack, com um
// reader que não lê. O caller segura p.mu.
func (p *Peer) setTestMicrophone(track *webrtc.TrackRemote) {
	p.audioTrack = track
	if old := p.fanouts["audio"]; old != nil {
		old.destroy()
	}
	p.fanouts["audio"] = startedFanout(track)
}

// Quem entra ouve quem já fala, e um microfone novo é ouvido, sem esperar o tick.
func TestVoiceIsRoutedWithoutWaitingForTheTick(t *testing.T) {
	m, room, sub := slotRoom(t)
	first := speakerIn(t, m, room, "user-a", &webrtc.TrackRemote{})
	sub.publishSlots(newSlots{audio: []*slot{
		{peer: sub, local: mustAudioTrack(t, "papo-audio-0")},
		{peer: sub, local: mustAudioTrack(t, "papo-audio-1")},
	}})
	if !hears(sub, first) {
		t.Fatal("quem entrou não ouve quem já falava até o próximo tick")
	}

	late, track := speakerIn(t, m, room, "user-b", nil), &webrtc.TrackRemote{}
	late.mu.Lock()
	late.fanouts["audio"] = startedFanout(track)
	late.mu.Unlock()
	late.onIncomingTrack(track, "0")
	if !hears(sub, late) {
		t.Fatal("o microfone que chegou não é ouvido até o próximo tick")
	}
}

// Ao desmutar, a voz não espera o banco dizer quem deve ser avisado.
func TestUnmuteRoutesBeforeLookingUpTheAudience(t *testing.T) {
	m, room, sub := slotRoom(t)
	sub.publishSlots(newSlots{audio: []*slot{{peer: sub, local: mustAudioTrack(t, "papo-audio-0")}}})
	pub := speakerIn(t, m, room, "user-a", &webrtc.TrackRemote{})
	pub.mu.Lock()
	pub.muted = true
	pub.mu.Unlock()

	release := stallAudience(t, m, room)
	defer release()
	room.setMuted("user-a", false)
	if !hears(sub, pub) {
		t.Fatal("a voz esperou a consulta da audiência")
	}
}

// Um cálculo feito antes de o microfone ser trocado não destrói o reader novo:
// todos os que já ouviam a faixa nova ficariam sem som.
func TestStaleAudioSyncKeepsTheNewMicrophone(t *testing.T) {
	m, room, sub := slotRoom(t)
	sub.publishSlots(newSlots{audio: []*slot{{peer: sub, local: mustAudioTrack(t, "papo-audio-0")}}})
	pub := speakerIn(t, m, room, "user-a", &webrtc.TrackRemote{})

	room.mu.Lock()
	stale := room.audioSyncsLocked(room.audioViewsLocked(), time.Now())
	room.mu.Unlock()
	pub.mu.Lock()
	pub.setTestMicrophone(&webrtc.TrackRemote{})
	current := pub.fanouts["audio"]
	pub.mu.Unlock()
	room.syncAudio()
	for _, s := range stale {
		s.apply()
	}

	pub.mu.Lock()
	kept := pub.fanouts["audio"] == current
	pub.mu.Unlock()
	if !kept {
		t.Fatal("o cálculo antigo trocou o reader do microfone novo")
	}
	sub.mu.Lock()
	defer sub.mu.Unlock()
	fwd := sub.audioSlots[0].fwd
	if fwd == nil || fwd.fanout != current {
		t.Fatal("o slot não recebe o microfone novo")
	}
	select {
	case <-fwd.done:
		t.Fatal("o forwarder do microfone novo foi encerrado")
	default:
	}
}

// hears diz se sub tem um slot de microfone recebendo pub.
func hears(sub, pub *Peer) bool {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	for _, s := range sub.audioSlots {
		if s.owner == pub {
			return true
		}
	}
	return false
}

// Desmutar roteia a voz na hora, não no próximo tick de 1 s.
func TestUnmuteRoutesImmediately(t *testing.T) {
	h := newVoiceTestHarness(t)
	a, b := h.joinCurrent("user-a"), h.joinCurrent("user-b")
	a.negotiate()
	b.negotiate()
	waitForConnected(t, a.pc)
	waitForConnected(t, b.pc)
	h.speak(a, nil)
	b.waitCount("a voz de A não chegou a B", "papo-audio-", micMarker, 1)

	room := h.m.getRoom(h.channel)
	speaker, listener := room.peer(a.userID), room.peer(b.userID)
	for i := 0; i < 5; i++ {
		if err := h.m.SetMuted(h.channel, a.userID, a.clientID, true); err != nil {
			t.Fatalf("SetMuted(true): %v", err)
		}
		room.tick()
		if hears(listener, speaker) {
			t.Fatal("A mutado continuou ocupando um slot de B")
		}
		if err := h.m.SetMuted(h.channel, a.userID, a.clientID, false); err != nil {
			t.Fatalf("SetMuted(false): %v", err)
		}
		if !hears(listener, speaker) {
			t.Fatal("A desmutou e B não o recebe até o próximo tick")
		}
	}
}

// Um cálculo de roteamento aplicado com atraso não desfaz um mais novo.
func TestStaleAudioSyncIsIgnored(t *testing.T) {
	h := newVoiceTestHarness(t)
	a, b := h.joinCurrent("user-a"), h.joinCurrent("user-b")
	a.negotiate()
	b.negotiate()
	waitForConnected(t, a.pc)
	h.speak(a, nil)
	b.waitCount("a voz de A não chegou a B", "papo-audio-", micMarker, 1)

	room := h.m.getRoom(h.channel)
	speaker, listener := room.peer(a.userID), room.peer(b.userID)
	listener.mu.Lock()
	stale := listener.audioRevision - 1
	listener.mu.Unlock()
	listener.setAudioSet(stale, nil, nil, nil)
	if !hears(listener, speaker) {
		t.Fatal("um cálculo antigo tirou A dos slots de B")
	}
}

// A rajada de candidates de um offer não consome a cota do mute, e a saída
// nunca é recusada.
func TestLeaveIsNeverRateLimited(t *testing.T) {
	h := newVoiceTestHarness(t)
	h.m.cfg.VoiceSignalRateLimit, h.m.cfg.VoiceSignalRateBurst = 10, 20
	a := h.joinCurrent("user-a")
	a.negotiate()
	for i := 0; i < 40; i++ {
		if err := h.m.AddICECandidate(h.channel, a.userID, a.clientID,
			"candidate:1 1 udp 2130706431 192.0.2.1 5000 typ host", "0", 0); err != nil {
			t.Fatalf("candidate %d: %v", i, err)
		}
	}
	if err := h.m.SetMuted(h.channel, a.userID, a.clientID, false); err != nil {
		t.Fatalf("SetMuted depois dos candidates: %v", err)
	}

	muted := false
	for h.m.SetMuted(h.channel, a.userID, a.clientID, muted) == nil {
		muted = !muted
	}
	if err := h.m.Leave(h.channel, a.userID, a.clientID); err != nil {
		t.Fatalf("Leave com a cota esgotada: %v", err)
	}
	if h.m.getRoom(h.channel).hasPeer(a.userID) {
		t.Fatal("o usuário continuou na sala depois de sair")
	}
}

// Sem bundlePolicy max-bundle o browser manda os candidates de todas as m-lines,
// e só os da primeira servem: os outros não gastam a cota. Os que servem têm
// limite, e a rajada permitida cabe na fila de renegociação.
func TestOnlyUsefulCandidatesCount(t *testing.T) {
	const candidate = "candidate:1 1 udp 2130706431 192.0.2.1 5000 typ host"
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	a.negotiate()
	send := func(mid string, index int) error {
		return h.m.AddICECandidate(h.channel, a.userID, a.clientID, candidate, mid, index)
	}
	for i := 0; i < 10*iceCandidateBurst; i++ {
		if err := send("1", 1); err != nil {
			t.Fatalf("candidate %d de uma m-line sem transporte próprio: %v", i, err)
		}
		if err := send("", 1); err != nil {
			t.Fatalf("candidate %d sem mid: %v", i, err)
		}
	}

	h.m.cfg.VoiceSignalRateLimit, h.m.cfg.VoiceSignalRateBurst = 10, 20
	h.m.limiterMu.Lock()
	delete(h.m.limiters, a.userID)
	h.m.limiterMu.Unlock()
	accepted := 0
	for accepted < 2*iceCandidateBurst && send("0", 0) == nil {
		accepted++
	}
	if accepted < iceCandidateBurst || accepted == 2*iceCandidateBurst {
		t.Fatalf("%d candidates aceitos de uma vez, esperado cerca de %d", accepted, iceCandidateBurst)
	}
	if tokens := h.m.limiterFor(a.userID).ice.Tokens(); tokens >= 1 {
		t.Fatalf("a recusa não veio da cota, que ainda tem %.0f", tokens)
	}
	if queue := cap(h.m.getRoom(h.channel).peer(a.userID).renegQueue); iceCandidateBurst >= queue {
		t.Fatalf("a rajada de %d não cabe na fila de %d", iceCandidateBurst, queue)
	}

	h.m.cfg.VoiceSignalRateBurst = 200
	if got := h.m.limiterFor("outro").ice.Burst(); got != 200 {
		t.Fatalf("VOICE_SIGNAL_RATE_BURST=200 deixa a rajada de candidates em %d", got)
	}
}

// O voice_joined diz quantas faixas o servidor envia, antes do primeiro offer.
// O zero também vai: significa desligado, não desconhecido.
func TestVoiceJoinedAnnouncesSlots(t *testing.T) {
	h := newVoiceTestHarness(t)
	h.m.cfg.VoiceVideoSlots, h.m.cfg.VoiceAudioSlots, h.m.cfg.VoiceScreenAudioSlots = 5, 7, 0
	joined := make(chan any, 8)
	h.m.signaler.SendToClient = func(_ string, event any) { joined <- event }
	if err := h.m.Join(h.channel, "user-a", "conn-a", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}

	raw, err := json.Marshal(<-joined)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if want := `"receive_slots":{"video":5,"audio":7,"screen_audio":0}`; !strings.Contains(string(raw), want) {
		t.Fatalf("voice_joined = %s, esperado conter %s", raw, want)
	}
}

// slotsWithoutLine retorna os slots do participante sem m-line negociada: o que
// fosse colocado neles nunca chegaria.
func slotsWithoutLine(p *Peer) []string {
	mids := make(map[*webrtc.RTPSender]string)
	for _, transceiver := range p.PC().GetTransceivers() {
		mids[transceiver.Sender()] = transceiver.Mid()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var orphans []string
	for _, pool := range [][]*slot{p.videoSlots, p.audioSlots, p.screenAudioSlots} {
		for _, s := range pool {
			if mids[s.sender] == "" {
				orphans = append(orphans, s.local.ID())
			}
		}
	}
	return orphans
}

// Um cliente que oferece menos m-lines que os slots do servidor recebe tudo o
// que o servidor diz enviar: ninguém é colocado onde ele não ouve ou não vê.
func TestClientOfferingFewerLinesMissesNothingSilently(t *testing.T) {
	h := newVoiceTestHarness(t)
	h.m.cfg.VoiceVideoSlots, h.m.cfg.VoiceAudioSlots, h.m.cfg.VoiceScreenAudioSlots = 3, 4, 0
	viewer := h.join("viewer", 1, 1) // 2 m-lines de áudio (a do mic e mais uma) e 1 de vídeo
	viewer.negotiate()
	waitForConnected(t, viewer.pc)
	room := h.m.getRoom(h.channel)
	p := room.peer(viewer.userID)
	if orphans := slotsWithoutLine(p); len(orphans) > 0 {
		t.Fatalf("slots sem m-line: %v", orphans)
	}

	speakers := make([]*voiceTestClient, 4)
	for i := range speakers {
		speakers[i] = h.join(fmt.Sprintf("speaker-%d", i), 3, 0)
		speakers[i].negotiate()
		waitForConnected(t, speakers[i].pc)
		h.speak(speakers[i], nil)
	}
	viewer.waitCount("a primeira voz não chegou", "papo-audio-0", micMarker, 5)
	viewer.waitCount("a segunda voz não chegou", "papo-audio-1", micMarker, 5)
	room.tick()
	heard := 0
	for _, speaker := range speakers {
		if hears(p, room.peer(speaker.userID)) {
			heard++
		}
	}
	if heard != 2 {
		t.Fatalf("%d vozes roteadas para 2 m-lines", heard)
	}

	// Quem começa a falar toma a m-line de quem está quieto.
	for _, speaker := range speakers {
		if publisher := room.peer(speaker.userID); !hears(p, publisher) {
			room.noteAudioLevel(speaker.userID, -20)
			room.tick()
			if !hears(p, publisher) {
				t.Fatalf("%s falou e não tomou a m-line de quem está quieto", speaker.userID)
			}
			break
		}
	}

	first := cameraPublisher(t, h.m, room, "camera-0")
	second := cameraPublisher(t, h.m, room, "camera-1")
	defer first.close()
	defer second.close()
	if err := h.m.Subscribe(h.channel, viewer.userID, viewer.clientID, first.userID, "video"); err != nil {
		t.Fatalf("primeira assinatura: %v", err)
	}
	if err := h.m.Subscribe(h.channel, viewer.userID, viewer.clientID, second.userID, "video"); !errors.Is(err, ErrVoiceRoomFull) {
		t.Fatalf("assinatura sem m-line livre: %v, esperado ErrVoiceRoomFull", err)
	}
}

// M-lines oferecidas depois também recebem, até o limite do servidor.
func TestLinesOfferedLaterGetSlots(t *testing.T) {
	h := newVoiceTestHarness(t)
	h.m.cfg.VoiceVideoSlots = 2
	viewer := h.join("viewer", 0, 0)
	viewer.negotiate()
	waitForConnected(t, viewer.pc)
	room := h.m.getRoom(h.channel)
	p := room.peer(viewer.userID)
	camera := cameraPublisher(t, h.m, room, "camera")
	defer camera.close()
	subscribe := func() error {
		return h.m.Subscribe(h.channel, viewer.userID, viewer.clientID, camera.userID, "video")
	}
	if err := subscribe(); !errors.Is(err, ErrVoiceRoomFull) {
		t.Fatalf("assinatura sem m-line de vídeo: %v, esperado ErrVoiceRoomFull", err)
	}

	for i := 1; i <= 3; i++ {
		if _, err := viewer.pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
			Direction: webrtc.RTPTransceiverDirectionRecvonly,
		}); err != nil {
			t.Fatalf("AddTransceiverFromKind: %v", err)
		}
		answer := viewer.negotiate()
		if got, want := freeVideoSlots(p), min(i, 2); got != want {
			t.Fatalf("%d m-lines de vídeo: %d slots, esperado %d", i, got, want)
		}
		if got := strings.Count(answer, "a=msid:papo-video "); got != min(i, 2) {
			t.Fatalf("%d m-lines de vídeo: o answer envia em %d", i, got)
		}
	}
	if orphans := slotsWithoutLine(p); len(orphans) > 0 {
		t.Fatalf("slots sem m-line: %v", orphans)
	}
	if err := subscribe(); err != nil {
		t.Fatalf("assinatura depois de oferecer a m-line: %v", err)
	}
}

// Cada cliente recebe o que pediu no voice_join, até o máximo do servidor. Quem
// não pede fica com o padrão, mesmo oferecendo m-lines a mais.
func TestReceiveSlotsAreNegotiatedPerClient(t *testing.T) {
	ask := func(n uint) *uint { return &n }
	audio := func(voices, shares int) []string {
		var ids []string
		for i := range voices {
			ids = append(ids, fmt.Sprintf("papo-audio-%d", i))
		}
		for i := range shares {
			ids = append(ids, fmt.Sprintf("papo-screen-audio-%d", i))
		}
		return ids
	}

	h := newVoiceTestHarness(t) // padrão: 1 vídeo, 2 microfones, 1 áudio de tela
	h.m.cfg.VoiceMaxVideoSlots, h.m.cfg.VoiceMaxAudioSlots = 3, 5
	for _, tc := range []struct {
		name  string
		want  ReceiveSlotsRequest
		grant ReceiveSlots
	}{
		{"sem pedido", ReceiveSlotsRequest{}, ReceiveSlots{1, 2, 1}},
		{"mais que o maximo", ReceiveSlotsRequest{ask(100), ask(100), ask(100)}, ReceiveSlots{3, 5, 1}},
		{"entre o padrao e o maximo", ReceiveSlotsRequest{Video: ask(2), Audio: ask(4)}, ReceiveSlots{2, 4, 1}},
		{"menos que o padrao", ReceiveSlotsRequest{ask(0), ask(1), ask(1)}, ReceiveSlots{0, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Oferece sempre mais do que pode ser combinado, até o teto do SDP.
			c := h.joinWanting(tc.name, tc.want, 6, 4)
			joined := c.waitEvent("voice_joined", func(event any) bool {
				_, ok := event.(VoiceJoined)
				return ok
			}).(VoiceJoined)
			if joined.ReceiveSlots != tc.grant {
				t.Fatalf("receive_slots = %+v, esperado %+v", joined.ReceiveSlots, tc.grant)
			}

			answer := c.negotiate()
			sent := slices.DeleteFunc(audioMsidsInOrder(answer), func(id string) bool { return id == "" }) // m-lines sem uso
			if got, want := sent, audio(tc.grant.Audio, tc.grant.ScreenAudio); !slices.Equal(got, want) {
				t.Errorf("áudio no answer = %v, esperado %v", got, want)
			}
			if got := strings.Count(answer, "a=msid:papo-video "); got != tc.grant.Video {
				t.Errorf("vídeos no answer = %d, esperado %d", got, tc.grant.Video)
			}
		})
	}
}

// O máximo nunca fica abaixo do padrão: sem VOICE_MAX_*, pedir o que o servidor
// já dá a todos funciona.
func TestMaxReceiveSlotsIsAtLeastTheDefault(t *testing.T) {
	cfg := &config.Config{VoiceVideoSlots: 6, VoiceAudioSlots: 8, VoiceScreenAudioSlots: 2, VoiceMaxAudioSlots: 4}
	if got := maxReceiveSlots(cfg); got != (ReceiveSlots{6, 8, 2}) {
		t.Fatalf("máximo = %+v, esperado o padrão", got)
	}
}

// Quem sai para de receber: um forwarder esquecido no fanout de quem fica copia
// cada pacote até o publisher parar, e cada reentrada deixaria mais um.
func TestLeavingStopsReceiving(t *testing.T) {
	m, room, sub := slotRoom(t)
	sub.publishSlots(newSlots{
		video:       []*slot{{peer: sub, local: mustVideoTrack(t, "papo-video-0")}},
		audio:       []*slot{{peer: sub, local: mustAudioTrack(t, "papo-audio-0")}},
		screenAudio: []*slot{{peer: sub, local: mustAudioTrack(t, "papo-screen-audio-0")}},
	})
	pub := cameraPublisher(t, m, room, "user-a")
	defer pub.close()
	if err := sub.assignSlot(pub, "video"); err != nil {
		t.Fatalf("assignSlot: %v", err)
	}
	fanouts := map[string]*fanout{"audio": startedFanout(&webrtc.TrackRemote{}), "screen_audio": startedFanout(&webrtc.TrackRemote{})}
	pub.mu.Lock()
	fanouts["video"] = pub.fanouts["video"]
	pub.mu.Unlock()
	sub.mu.Lock()
	sub.audioSlots[0].assignWithFanout(pub, "audio", fanouts["audio"].track, fanouts["audio"])
	sub.screenAudioSlots[0].assignWithFanout(pub, "screen_audio", fanouts["screen_audio"].track, fanouts["screen_audio"])
	sub.mu.Unlock()

	sub.close()
	for kind, f := range fanouts {
		f.mu.RLock()
		left := len(f.subs)
		f.mu.RUnlock()
		if left != 0 {
			t.Errorf("%s: %d forwarders ainda copiam pacotes para quem saiu", kind, left)
		}
	}
}
