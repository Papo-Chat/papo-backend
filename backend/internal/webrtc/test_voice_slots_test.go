package webrtc

import (
	"errors"
	"testing"
	"time"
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
	h.m.ClientOffline(a.userID, a.clientID)
	b.negotiate()

	viewer := h.m.getRoom(h.channel).peer(b.userID)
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

	pub.close()
	if err := sub.subscribeTrack(pub, kind.kind); !errors.Is(err, ErrVoiceNotFound) {
		t.Fatalf("subscribe a um peer fechado: %v, esperado ErrVoiceNotFound", err)
	}
	if freeVideoSlots(sub) != 1 {
		t.Fatal("o slot ficou preso a um peer fechado")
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
