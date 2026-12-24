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
