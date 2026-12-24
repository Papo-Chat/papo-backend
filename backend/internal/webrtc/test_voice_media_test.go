package webrtc

import (
	"testing"
	"time"

	"github.com/pion/rtcp"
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
