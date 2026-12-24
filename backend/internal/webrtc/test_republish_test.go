package webrtc

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Primeiro byte do payload: no VP8 os dois são o descritor de um keyframe
// (S=1, PID=0); o stale liga também o bit N, que o forwarder ignora.
const (
	freshMarker byte = 0x10
	staleMarker byte = 0x30
)

// republishKind descreve um kind publicável e como o cliente liga e desliga a
// intenção dele.
type republishKind struct {
	kind     string
	codec    webrtc.RTPCodecCapability
	prefix   string // track id dos slots de B que o recebem
	intent   func(h *voiceTestHarness, c *voiceTestClient, on bool)
	announce func(state VoiceStateUpdate) bool
}

func republishKinds() []republishKind {
	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	opus := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}
	screen := func(h *voiceTestHarness, c *voiceTestClient, on bool) {
		var err error
		if on {
			err = h.m.StartScreenShare(h.channel, c.userID, c.clientID)
		} else {
			err = h.m.StopScreenShare(h.channel, c.userID, c.clientID)
		}
		if err != nil {
			h.t.Fatalf("screen share %v: %v", on, err)
		}
	}
	return []republishKind{
		{
			kind:   "video",
			codec:  vp8,
			prefix: "papo-video-",
			intent: func(h *voiceTestHarness, c *voiceTestClient, on bool) {
				if err := h.m.SetCameraOn(h.channel, c.userID, c.clientID, on); err != nil {
					h.t.Fatalf("SetCameraOn(%v): %v", on, err)
				}
			},
			announce: func(s VoiceStateUpdate) bool { return s.CameraOn },
		},
		{
			kind:     "screen",
			codec:    vp8,
			prefix:   "papo-video-",
			intent:   screen,
			announce: func(s VoiceStateUpdate) bool { return s.ScreenSharing },
		},
		{
			kind:     "screen_audio",
			codec:    opus,
			prefix:   "papo-screen-audio-",
			intent:   screen,
			announce: func(s VoiceStateUpdate) bool { return s.ScreenAudio },
		},
	}
}

// publication é a m-line sendonly de um kind no cliente de teste. Ela continua
// sendonly durante toda a vida da PC, como no cliente atual: desligar é só a
// intenção mais o fim dos pacotes.
type publication struct {
	t           *testing.T
	track       *webrtc.TrackLocalStaticRTP
	transceiver *webrtc.RTPTransceiver
	marker      atomic.Uint32 // 0: parado
	seq         atomic.Uint32 // último sequence number escrito
}

// publish acrescenta a m-line e começa a escrever um pacote a cada 10 ms
// enquanto houver marker. Os sequence numbers avançam de 2 em 2, deixando
// livres os ímpares para simular um pacote atrasado que nunca foi recebido.
func publish(t *testing.T, c *voiceTestClient, kind republishKind) *publication {
	t.Helper()
	track, err := webrtc.NewTrackLocalStaticRTP(kind.codec, kind.kind+"-"+c.userID, kind.kind)
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP: %v", err)
	}
	transceiver, err := c.pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	if err != nil {
		t.Fatalf("AddTransceiverFromTrack(%s): %v", kind.kind, err)
	}
	pub := &publication{t: t, track: track, transceiver: transceiver}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			if marker := byte(pub.marker.Load()); marker != 0 {
				pub.write(uint16(pub.seq.Add(2)), marker)
			}
		}
	}()
	return pub
}

func (p *publication) send(marker byte) { p.marker.Store(uint32(marker)) }

// pause para de escrever e espera o último pacote sair.
func (p *publication) pause() {
	p.marker.Store(0)
	time.Sleep(50 * time.Millisecond)
}

func (p *publication) write(seq uint16, marker byte) {
	_ = p.track.WriteRTP(&rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 1500},
		Payload: []byte{marker, 0x00, 0x9d, 0x01, 0x2a},
	})
}

// waitAnnounced espera o voice_state_update de user com o kind em want.
func (h *voiceTestHarness) waitAnnounced(kind republishKind, userID string, want bool) {
	h.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event := <-h.broadcasts:
			state, ok := event.(VoiceStateUpdate)
			if ok && state.UserID == userID && kind.announce(state) == want {
				return
			}
		case <-timeout:
			h.t.Fatalf("timeout esperando %s=%v de %s", kind.kind, want, userID)
		}
	}
}

// neverAnnounced falha se o kind for anunciado como publicado durante span.
func (h *voiceTestHarness) neverAnnounced(kind republishKind, userID string, span time.Duration, why string) {
	h.t.Helper()
	timeout := time.After(span)
	for {
		select {
		case event := <-h.broadcasts:
			state, ok := event.(VoiceStateUpdate)
			if ok && state.UserID == userID && kind.announce(state) {
				h.t.Fatalf("%s anunciado como publicado %s", kind.kind, why)
			}
		case <-timeout:
			return
		}
	}
}

// waitDrained espera o reader da track parada drenar até wantSeq, para que
// pacotes enfileirados antes da parada não disparem o anúncio armado depois.
func (h *voiceTestHarness) waitDrained(c *voiceTestClient, kind string, wantSeq uint16) {
	h.t.Helper()
	peer := h.m.getRoom(h.channel).peer(c.userID)
	if peer == nil {
		h.t.Fatalf("peer %s ausente", c.userID)
	}
	peer.mu.Lock()
	f := peer.fanouts[kind]
	peer.mu.Unlock()
	if f == nil {
		h.t.Fatalf("fanout %s ausente", kind)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if newest := f.newestSeq.Load(); newest >= 0 && !seqNewer(wantSeq, uint16(newest)) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("timeout esperando reader de %s drenar até seq %d (newest=%d)", kind, wantSeq, f.newestSeq.Load())
}

// republishRoom monta A (publica kind) e B (assiste), conectados e com a voz
// de A correndo, e a primeira publicação de A já anunciada com o marker
// stale, sem ninguém assinando.
func republishRoom(t *testing.T, kind republishKind) (*voiceTestHarness, *voiceTestClient, *voiceTestClient, *publication) {
	t.Helper()
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	b := h.joinCurrent("user-b")
	a.negotiate()
	b.negotiate()
	waitForConnected(t, a.pc)
	waitForConnected(t, b.pc)
	h.speak(a, nil)

	kind.intent(h, a, true)
	pub := publish(t, a, kind)
	a.negotiate()
	pub.send(staleMarker)
	h.waitAnnounced(kind, a.userID, true)
	// Pacotes da publicação anterior, lidos e descartados sem assinante.
	time.Sleep(300 * time.Millisecond)
	return h, a, b, pub
}

// TestRepublishConfirmedByFreshRTP: desligar mantendo a m-line sendonly e
// ligar de novo no mesmo mid anuncia o kind outra vez, mas só quando chega RTP
// novo, mesmo sem ninguém ter assinado a publicação anterior. Nem o que ficou
// no buffer dela, nem um pacote atrasado dela, nem a intenção sozinha
// confirmam a volta; quem assina depois recebe só a publicação nova.
func TestRepublishConfirmedByFreshRTP(t *testing.T) {
	for _, kind := range republishKinds() {
		t.Run(kind.kind, func(t *testing.T) {
			h, a, b, pub := republishRoom(t, kind)

			kind.intent(h, a, false)
			pub.pause()
			a.negotiate()
			h.waitAnnounced(kind, a.userID, false)
			h.waitDrained(a, kind.kind, uint16(pub.seq.Load()))

			// A volta: intenção e oferta, ainda sem pacotes.
			kind.intent(h, a, true)
			a.negotiate()
			h.neverAnnounced(kind, a.userID, time.Second, "pela intenção ou pelo buffer da publicação anterior")

			// Um pacote da publicação anterior que chega atrasado.
			pub.write(uint16(pub.seq.Load()-1), staleMarker)
			h.neverAnnounced(kind, a.userID, 300*time.Millisecond, "por um pacote atrasado da publicação anterior")

			pub.send(freshMarker)
			h.waitAnnounced(kind, a.userID, true)

			if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
				t.Fatalf("Subscribe(%s): %v", kind.kind, err)
			}
			b.waitCount("a publicação nova não chegou a B", kind.prefix, freshMarker, 5)
			if n := b.count(kind.prefix, staleMarker); n != 0 {
				t.Fatalf("B recebeu %d pacotes da publicação anterior", n)
			}
		})
	}
}

// TestRepublishCancelledByStop: uma volta que é desligada antes do primeiro
// pacote não é anunciada pelos pacotes que chegam depois.
func TestRepublishCancelledByStop(t *testing.T) {
	kind := republishKinds()[0]
	h, a, _, pub := republishRoom(t, kind)

	kind.intent(h, a, false)
	pub.pause()
	a.negotiate()
	h.waitAnnounced(kind, a.userID, false)
	h.waitDrained(a, kind.kind, uint16(pub.seq.Load()))

	kind.intent(h, a, true)
	a.negotiate()
	kind.intent(h, a, false)
	a.negotiate()
	pub.send(freshMarker)
	h.neverAnnounced(kind, a.userID, time.Second, "depois de desligado de novo")

	kind.intent(h, a, true)
	a.negotiate()
	h.waitAnnounced(kind, a.userID, true)
}

// TestRepublishWithSubscriber: com B assinando, cada volta é anunciada pelo
// RTP novo e B volta a receber depois de assinar de novo.
func TestRepublishWithSubscriber(t *testing.T) {
	kind := republishKinds()[0]
	h, a, b, pub := republishRoom(t, kind)
	subscribe := func() {
		if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
	}
	subscribe()
	b.waitCount("a primeira publicação não chegou a B", kind.prefix, staleMarker, 5)

	for cycle := 0; cycle < 2; cycle++ {
		kind.intent(h, a, false)
		pub.pause()
		a.negotiate()
		h.waitAnnounced(kind, a.userID, false)

		before := b.count(kind.prefix, freshMarker)
		kind.intent(h, a, true)
		pub.send(freshMarker)
		a.negotiate()
		h.waitAnnounced(kind, a.userID, true)
		subscribe()
		b.waitCount("a volta não chegou a B", kind.prefix, freshMarker, before+5)
	}
}

// TestRepublishNeverAnnouncesStoppedReceiver: um cliente que desliga pondo a
// m-line em inactive faz o pion parar o receiver e trocá-lo por outro na
// volta. A track antiga, com pacotes ainda no buffer, nunca é anunciada; o
// RTP que chega depois da volta continua anunciado pelo OnTrack do receiver
// novo, como antes desta correção.
func TestRepublishNeverAnnouncesStoppedReceiver(t *testing.T) {
	kind := republishKinds()[0]
	h, a, _, pub := republishRoom(t, kind)

	kind.intent(h, a, false)
	pub.pause()
	a.negotiateOffering(func(sdp string) string {
		return strings.Replace(sdp, "a=sendonly", "a=inactive", 1)
	})
	h.waitAnnounced(kind, a.userID, false)

	kind.intent(h, a, true)
	a.negotiate()
	h.neverAnnounced(kind, a.userID, time.Second, "pela track do receiver parado")

	// RTP novo chega ao receiver novo e é anunciado pelo OnTrack, como antes.
	pub.send(freshMarker)
	h.waitAnnounced(kind, a.userID, true)
}

// Ligar, desligar e ligar depressa: o primeiro pacote chega só depois do offer que
// desligou. O pion anuncia a track uma vez, então jogá-la fora ali deixava a mídia
// muda até o fim da call.
func TestTrackArrivingAfterTheStopIsKept(t *testing.T) {
	for _, kind := range republishKinds() {
		t.Run(kind.kind, func(t *testing.T) {
			t.Parallel()
			h := newVoiceTestHarness(t)
			a, b := h.joinCurrent("user-a"), h.joinCurrent("user-b")
			a.negotiate()
			b.negotiate()
			waitForConnected(t, a.pc)
			waitForConnected(t, b.pc)

			kind.intent(h, a, true)
			pub := publish(t, a, kind)
			a.negotiate()
			kind.intent(h, a, false)
			a.negotiate()
			for range 2 {
				pub.write(uint16(pub.seq.Add(2)), staleMarker)
			}
			h.neverAnnounced(kind, a.userID, 300*time.Millisecond, "depois de desligado")

			kind.intent(h, a, true)
			a.negotiate()
			pub.send(freshMarker)
			h.waitAnnounced(kind, a.userID, true)
			if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			b.waitCount("a mídia religada não chegou a B", kind.prefix, freshMarker, 5)
		})
	}
}

// A track atrasada de uma m-line desligada não toma o lugar da câmera nem do
// microfone que já está no ar em outra.
func TestLateTrackDoesNotReplaceTheOneOnAir(t *testing.T) {
	for kind, role := range map[string]trackRole{"video": roleCamera, "audio": roleAudio} {
		t.Run(kind, func(t *testing.T) {
			m, room, _ := slotRoom(t)
			pub := cameraPublisher(t, m, room, "user-a")
			defer pub.close()
			onAir := &webrtc.TrackRemote{}
			pub.mu.Lock()
			pub.midRole["1"], pub.midRole["7"] = role, role
			pub.activeMidRole = map[string]trackRole{"1": role}
			pub.audioTrack, pub.videoTrack = onAir, onAir
			pub.mu.Unlock()

			pub.onIncomingTrack(&webrtc.TrackRemote{}, "7")
			if pub.trackOfKind(kind) != onAir {
				t.Fatal("a track atrasada tirou do ar a que estava em uso")
			}
		})
	}
}

// Um anúncio que atrasou até a mídia parar e voltar não vale pela volta.
func TestAnnouncementOfAnEarlierPublicationIsVoid(t *testing.T) {
	m, room, _ := slotRoom(t)
	pub := cameraPublisher(t, m, room, "user-a")
	defer pub.close()
	track := pub.trackOfKind("video")

	pub.bumpPublishEpoch("video")
	pub.announceTrack("video", 0, track)
	if pub.state().CameraOn {
		t.Fatal("o anúncio da publicação anterior valeu para a nova")
	}
	pub.announceTrack("video", 1, track)
	if !pub.state().CameraOn {
		t.Fatal("o anúncio da publicação atual não valeu")
	}
}
