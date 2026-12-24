package webrtc

import (
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

func TestLastSentLayer(t *testing.T) {
	for in, want := range map[string]string{
		"send q;h;f":            "f",
		"send q;h;~f":           "f",
		"recv a;b send q;h,h2":  "h",
		"send 1,2;3,4 recv a;b": "3",
		"recv a;b":              "",
		"send":                  "",
		"":                      "",
	} {
		if got := lastSentLayer(in); got != want {
			t.Errorf("lastSentLayer(%q) = %q, esperado %q", in, got, want)
		}
	}
}

func TestOfferWithoutSimulcastIsUntouched(t *testing.T) {
	offer := "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=mid:0\r\na=sendonly\r\n"
	if got := withoutSimulcast(offer); got != offer {
		t.Fatalf("offer mudou:\n%s", got)
	}
}

// Um cliente que oferece três camadas manda uma: o answer só aceita a maior, e quem
// assiste a recebe inteira, mesmo que o cliente insista em mandar as outras. Antes,
// cada camada tomava o lugar da anterior e nada chegava a quem assistia.
func TestSimulcastPublisherIsSeen(t *testing.T) {
	kind := republishKinds()[0]
	h := newVoiceTestHarness(t)
	a, b := h.joinCurrent("user-a"), h.joinCurrent("user-b")
	a.negotiate()
	b.negotiate()
	waitForConnected(t, a.pc)
	waitForConnected(t, b.pc)

	kind.intent(h, a, true)
	rids := []string{"q", "h", "f"}
	markers := []byte{0x10, 0x30, 0x50} // todos começam um keyframe VP8
	layers := make([]*webrtc.TrackLocalStaticRTP, len(rids))
	var transceiver *webrtc.RTPTransceiver
	for i, rid := range rids {
		track, err := webrtc.NewTrackLocalStaticRTP(kind.codec, "camera", "camera", webrtc.WithRTPStreamID(rid))
		if err != nil {
			t.Fatalf("NewTrackLocalStaticRTP: %v", err)
		}
		layers[i] = track
		if i > 0 {
			if err := transceiver.Sender().AddEncoding(track); err != nil {
				t.Fatalf("AddEncoding(%s): %v", rid, err)
			}
			continue
		}
		transceiver, err = a.pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if err != nil {
			t.Fatalf("AddTransceiverFromTrack: %v", err)
		}
	}
	answer := a.negotiate()
	if !strings.Contains(answer, "a=simulcast:recv f\r\n") {
		t.Fatalf("o answer não aceita só a maior camada:\n%s", answer)
	}

	var midID, ridID uint8
	for _, extension := range transceiver.Sender().GetParameters().HeaderExtensions {
		switch extension.URI {
		case sdp.SDESMidURI:
			midID = uint8(extension.ID)
		case sdp.SDESRTPStreamIDURI:
			ridID = uint8(extension.ID)
		}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	defer func() { close(stop); <-done }()
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for seq := uint16(1); ; seq++ {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			for i, track := range layers {
				packet := &rtp.Packet{
					Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 900},
					Payload: []byte{markers[i], 0x00, 0x9d, 0x01, 0x2a},
				}
				_ = packet.SetExtension(midID, []byte(transceiver.Mid()))
				_ = packet.SetExtension(ridID, []byte(rids[i]))
				_ = track.WriteRTP(packet)
			}
		}
	}()

	h.waitAnnounced(kind, a.userID, true)
	if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	b.waitCount("a camada maior não chegou", kind.prefix, markers[2], 30)
	if q, m := b.count(kind.prefix, markers[0]), b.count(kind.prefix, markers[1]); q+m != 0 {
		t.Fatalf("chegaram %d e %d pacotes das camadas recusadas", q, m)
	}
}
