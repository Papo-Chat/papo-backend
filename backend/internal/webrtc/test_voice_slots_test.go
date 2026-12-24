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
