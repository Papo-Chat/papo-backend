package webrtc

import (
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

// Um vídeo que ninguém assiste é lido assim mesmo: o que não é lido sai como
// perdido no feedback TWCC e derruba a estimativa de banda do publisher.
func TestUnwatchedVideoIsRead(t *testing.T) {
	for _, kind := range republishKinds()[:2] {
		t.Run(kind.kind, func(t *testing.T) {
			h, a, _, pub := republishRoom(t, kind)
			h.waitDrained(a, kind.kind, uint16(pub.seq.Load()))
		})
	}
}

// Os sender reports do publisher são processados: os receiver reports que ele
// recebe trazem LSR, sem o qual não há como medir o RTT.
func TestReceiverReportsCarryLastSenderReport(t *testing.T) {
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	a.negotiate()
	waitForConnected(t, a.pc)
	h.speak(a, nil)

	withLSR := make(chan struct{}, 1)
	sender := a.pc.GetSenders()[0]
	go func() {
		for {
			packets, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, packet := range packets {
				report, ok := packet.(*rtcp.ReceiverReport)
				if !ok {
					continue
				}
				for _, r := range report.Reports {
					if r.LastSenderReport != 0 {
						select {
						case withLSR <- struct{}{}:
						default:
						}
					}
				}
			}
		}
	}()
	select {
	case <-withLSR:
	case <-time.After(6 * time.Second):
		t.Fatal("nenhum receiver report com LSR: o publisher não mede o RTT")
	}
}

// Uma retransmissão que chega mais de 64 pacotes depois ainda é aceita.
func TestLateRetransmissionIsAccepted(t *testing.T) {
	kind := republishKinds()[1]
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	a.negotiate()
	waitForConnected(t, a.pc)
	kind.intent(h, a, true)
	pub := publish(t, a, kind)
	a.negotiate()

	const lost, last = 50, 400
	pub.write(1, freshMarker)
	h.waitAnnounced(kind, a.userID, true)
	peer := h.m.getRoom(h.channel).peer(a.userID)
	fan := peer.fanoutFor(kind.kind, peer.trackOfKind(kind.kind))
	tap := &forwarder{kind: "audio", fanout: fan, ch: make(chan *rtp.Packet, last), done: make(chan struct{})}
	fan.subscribe(tap)

	for seq := uint16(2); seq <= last; seq++ {
		if seq != lost {
			pub.write(seq, freshMarker)
		}
		if seq%20 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	pub.write(lost, freshMarker)

	timeout := time.After(5 * time.Second)
	for {
		select {
		case pkt := <-tap.ch:
			if pkt.SequenceNumber == lost {
				return
			}
		case <-timeout:
			t.Fatal("a retransmissão atrasada foi descartada")
		}
	}
}

// O timestamp nunca volta quando outro publisher ocupa o slot, avança o tempo
// que o slot ficou parado e mantém o espaçamento da origem.
func TestTimestampMovesForwardAcrossSources(t *testing.T) {
	const second = 90000
	for _, start := range []uint32{0, 1000, 1 << 31, 1<<32 - 1} { // origem do segundo publisher
		tr := &ssnTranslator{}
		first, next := &forwarder{kind: "video"}, &forwarder{kind: "video"}
		seq := uint16(0)
		forward := func(fwd *forwarder, ts uint32) uint32 {
			t.Helper()
			seq++
			pkt := &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts}}
			if tr.forward(pkt, fwd) != forwardWrite {
				t.Fatal("pacote do ocupante atual foi recusado")
			}
			return pkt.Timestamp
		}

		tr.begin(first)
		if got := forward(first, 5000); got != 5000 {
			t.Fatalf("primeiro ocupante: timestamp = %d, esperado o do publisher", got)
		}
		last := forward(first, 8000)
		forward(first, 5000) // atrasado: não pode virar a referência

		tr.lastAt = tr.lastAt.Add(-10 * time.Second)
		tr.begin(next)
		got := forward(next, start)
		if gap := int32(got - last); gap < 10*second || gap > 11*second {
			t.Fatalf("origem %d: salto de %d, esperado cerca de 10 s", start, gap)
		}
		if delta := forward(next, start+3000) - got; delta != 3000 {
			t.Fatalf("origem %d: espaçamento = %d, esperado 3000", start, delta)
		}
		tr.restart(next) // novo keyframe do mesmo publisher
		if delta := forward(next, start+9000) - got; delta != 9000 {
			t.Fatalf("origem %d: restart mudou o timestamp (%d, esperado 9000)", start, delta)
		}

		tr.lastAt = tr.lastAt.Add(-24 * time.Hour)
		last = got + 9000
		tr.begin(first)
		if gap := int32(forward(first, start) - last); gap <= 0 {
			t.Fatalf("origem %d: voltou no tempo depois de um dia parado (%d)", start, gap)
		}
	}
}

// Cada ouvinte recebe a sua cópia das extensões RTP: os interceptors gravam nelas
// o número TWCC da conexão de cada um.
func TestListenersDoNotShareExtensions(t *testing.T) {
	const id = 3
	fan := newFanout(nil)
	listeners := make([]*forwarder, 2)
	for i := range listeners {
		listeners[i] = &forwarder{kind: "audio", fanout: fan, ch: make(chan *rtp.Packet, 1), done: make(chan struct{})}
		fan.subscribe(listeners[i])
	}
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2}}
	if err := pkt.SetExtension(id, []byte{0, 0}); err != nil {
		t.Fatalf("SetExtension: %v", err)
	}
	fan.distribute(pkt)
	first, second := <-listeners[0].ch, <-listeners[1].ch
	if err := first.SetExtension(id, []byte{0, 9}); err != nil {
		t.Fatalf("SetExtension: %v", err)
	}
	if got := second.GetExtension(id); got[1] != 0 {
		t.Fatalf("um ouvinte recebeu o número TWCC do outro: %v", got)
	}
}

// Payloads VP8 de teste. O primeiro byte é o descritor, contado pelo cliente; o
// segundo diz se o frame é um keyframe (bit 0 em zero).
const (
	keyframeMarker     = 0x10
	lateKeyframeMarker = 0x30 // também início de frame, com o bit N
)

func writeVP8(pub *publication, seq uint16, marker byte, keyframe bool) {
	tag := byte(1)
	if keyframe {
		tag = 0
	}
	_ = pub.track.WriteRTP(&rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 1500},
		Payload: []byte{marker, tag, 0x9d, 0x01, 0x2a},
	})
}

// cameraRoom monta A com a câmera ligada e um keyframe já lido, e B sem assinar.
func cameraRoom(t *testing.T) (*voiceTestHarness, *voiceTestClient, *voiceTestClient, *publication, republishKind) {
	t.Helper()
	kind := republishKinds()[0]
	h := newVoiceTestHarness(t)
	a, b := h.joinCurrent("user-a"), h.joinCurrent("user-b")
	a.negotiate()
	b.negotiate()
	waitForConnected(t, a.pc)
	waitForConnected(t, b.pc)
	kind.intent(h, a, true)
	pub := publish(t, a, kind)
	a.negotiate()
	writeVP8(pub, 1, keyframeMarker, true)
	h.waitAnnounced(kind, a.userID, true)
	h.waitDrained(a, kind.kind, 1)
	return h, a, b, pub, kind
}

// O início de um keyframe que chega retransmitido, depois de o resto do frame ter
// sido descartado, não encerra a espera: o vídeo continuaria indecifrável, e sem
// ninguém pedindo outro keyframe.
func TestLateKeyframeStartDoesNotEndTheWait(t *testing.T) {
	h, a, b, pub, kind := cameraRoom(t)
	if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	const lost, last = 10, 200
	for seq := uint16(2); seq <= last; seq++ {
		if seq != lost {
			writeVP8(pub, seq, keyframeMarker, false)
		}
		if seq%20 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	h.waitDrained(a, kind.kind, last)
	writeVP8(pub, lost, lateKeyframeMarker, true)
	time.Sleep(100 * time.Millisecond)
	writeVP8(pub, last+1, keyframeMarker, true)
	b.waitCount("o keyframe novo não chegou", kind.prefix, keyframeMarker, 1)
	if got := b.count(kind.prefix, lateKeyframeMarker); got != 0 {
		t.Fatal("o início retransmitido de um keyframe descartado foi encaminhado")
	}
}
