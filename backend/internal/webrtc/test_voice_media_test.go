package webrtc

import (
	"encoding/binary"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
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

	reports := make(chan uint32, 64)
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
					select {
					case reports <- r.LastSenderReport:
					default:
					}
				}
			}
		}
	}()
	// Dois valores: um só não mostraria uma leitura que parou no primeiro.
	seen := make(map[uint32]bool)
	timeout := time.After(8 * time.Second)
	for len(seen) < 2 {
		select {
		case lsr := <-reports:
			if lsr != 0 {
				seen[lsr] = true
			}
		case <-timeout:
			t.Fatalf("%d sender reports refletidos: o publisher não mede o RTT", len(seen))
		}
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

	const lost, last = 50, 1000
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
	origins := []uint32{0, 5000, 1 << 31, 3 << 30, 1<<32 - 1} // cada publisher começa num valor aleatório
	for _, tc := range []struct {
		kind  string
		clock int32
	}{{"video", 90000}, {"audio", 48000}} {
		for _, origin := range origins {
			for _, start := range origins {
				tr := &ssnTranslator{}
				first, next := &forwarder{kind: tc.kind}, &forwarder{kind: tc.kind}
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
				// gap troca o ocupante e retorna o salto do último timestamp ao
				// primeiro do novo.
				gap := func(to *forwarder, last, ts uint32) (uint32, int32) {
					t.Helper()
					tr.begin(to)
					got := forward(to, ts)
					return got, int32(got - last)
				}

				tr.begin(first)
				if got := forward(first, origin); got != origin {
					t.Fatalf("primeiro ocupante: timestamp = %d, esperado o do publisher (%d)", got, origin)
				}
				tr.lastAt = tr.lastAt.Add(-30 * time.Minute) // assistido por meia hora
				last := forward(first, origin+3000)
				forward(first, origin) // atrasado: não pode virar a referência

				got, jump := gap(next, last, start)
				if jump < tc.clock/50 || jump > tc.clock {
					t.Fatalf("%s %d→%d: troca imediata saltou %d, esperado de 20 ms a 1 s", tc.kind, origin, start, jump)
				}
				if delta := forward(next, start+3000) - got; delta != 3000 {
					t.Fatalf("%s %d→%d: espaçamento = %d, esperado 3000", tc.kind, origin, start, delta)
				}
				tr.restart(next) // novo keyframe do mesmo publisher
				last = forward(next, start+9000)
				if last-got != 9000 {
					t.Fatalf("%s %d→%d: restart mudou o timestamp (%d, esperado 9000)", tc.kind, origin, start, last-got)
				}

				tr.lastAt = tr.lastAt.Add(-10 * time.Second)
				last, jump = gap(first, last, origin)
				if jump < 10*tc.clock || jump > 11*tc.clock {
					t.Fatalf("%s %d→%d: salto de %d depois de 10 s parado", tc.kind, origin, start, jump)
				}
				tr.lastAt = tr.lastAt.Add(-24 * time.Hour)
				if _, jump = gap(next, last, start); jump <= 0 {
					t.Fatalf("%s %d→%d: voltou no tempo depois de um dia parado (%d)", tc.kind, origin, start, jump)
				}
			}
		}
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

// Quem assina depois do keyframe inicial, que já foi lido e descartado, recebe
// outro porque o servidor o pede, mesmo numa tela parada, sem pacote nenhum.
func TestLateViewerGetsAKeyframe(t *testing.T) {
	for name, moving := range map[string]bool{"em movimento": true, "tela parada": false} {
		t.Run(name, func(t *testing.T) {
			h, a, b, pub, kind := cameraRoom(t)
			requested := make(chan struct{}, 64)
			go func() {
				for {
					packets, _, err := pub.transceiver.Sender().ReadRTCP()
					if err != nil {
						return
					}
					for _, packet := range packets {
						if _, ok := packet.(*rtcp.PictureLossIndication); ok {
							requested <- struct{}{}
						}
					}
				}
			}()
			stop := make(chan struct{})
			t.Cleanup(func() { close(stop) })
			go func() {
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				seq := uint16(1)
				for {
					select {
					case <-stop:
						return
					case <-requested:
						seq++
						writeVP8(pub, seq, lateKeyframeMarker, true)
					case <-ticker.C:
						if moving {
							seq++
							writeVP8(pub, seq, keyframeMarker, false)
						}
					}
				}
			}()

			if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			b.waitCount("quem assinou depois ficou sem keyframe", kind.prefix, lateKeyframeMarker, 1)
		})
	}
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

// As extensões RTP são divididas entre os ouvintes: numerar o envio de um não
// muda o pacote dos outros nem o guardado para retransmissão.
func TestListenersDoNotShareExtensions(t *testing.T) {
	const id = 3
	info := &interceptor.StreamInfo{
		MimeType:            webrtc.MimeTypeOpus,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: sdp.TransportCCURI, ID: id}},
	}
	var sent []uint16
	wire := interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		sent = append(sent, binary.BigEndian.Uint16(h.GetExtension(id)))
		return 0, nil
	})
	first, second := newDownlink(), newDownlink()
	second.nextSeq = 900
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2}}
	if err := pkt.SetExtension(id, []byte{0xAB, 0xCD}); err != nil {
		t.Fatalf("SetExtension: %v", err)
	}
	for _, d := range []*downlink{first, second, first} { // o terceiro é uma retransmissão
		if _, err := d.BindLocalStream(info, wire).Write(&pkt.Header, nil, nil); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if want := []uint16{0, 900, 1}; !slices.Equal(sent, want) {
		t.Fatalf("números TWCC enviados: %v, esperado %v", sent, want)
	}
	if got := pkt.GetExtension(id); got[0] != 0xAB || got[1] != 0xCD {
		t.Fatalf("a numeração de um ouvinte mudou o pacote dos outros: %v", got)
	}
}

// Quem assina provoca um keyframe, não uma rajada: cada um a mais vai para todos os
// espectadores.
func TestSubscribingAsksForOneKeyframe(t *testing.T) {
	h, a, b, pub, kind := cameraRoom(t)
	plis := countPLIs(pub)
	answered := int64(0)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for seq := uint16(2); ; seq++ {
			select {
			case <-stop:
				return
			case <-ticker.C:
				key := plis.Load() > answered
				if key {
					answered = plis.Load()
				}
				writeVP8(pub, seq, keyframeMarker, key)
			}
		}
	}()
	defer func() { close(stop); <-done }()
	if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	b.waitCount("o vídeo não chegou", kind.prefix, keyframeMarker, 1)
	time.Sleep(1400 * time.Millisecond)
	if got := plis.Load(); got != 1 {
		t.Fatalf("%d keyframes pedidos por uma assinatura, esperado 1", got)
	}
}

// Muitos espectadores pedindo keyframes viram um pedido por intervalo, e o último
// não se perde: quem pediu logo depois de um keyframe sair ainda precisa de outro.
func TestKeyframeRequestsAreSpaced(t *testing.T) {
	h, a, _, pub, _ := cameraRoom(t)
	plis := countPLIs(pub)
	peer := h.m.getRoom(h.channel).peer(a.userID)
	peer.mu.Lock()
	f := peer.fanouts["video"]
	peer.mu.Unlock()

	const span = 1200 * time.Millisecond
	for start := time.Now(); time.Since(start) < span; time.Sleep(5 * time.Millisecond) {
		peer.requestKeyframe(f)
	}
	time.Sleep(2 * keyframeSpacing)
	if got, most := plis.Load(), int64(span/keyframeSpacing)+2; got < 3 || got > most {
		t.Fatalf("%d keyframes pedidos em %v, esperado de 3 a %d", got, span, most)
	}

	time.Sleep(keyframeSpacing)
	plis.Store(0)
	peer.requestKeyframe(f)
	peer.requestKeyframe(f)
	time.Sleep(3 * keyframeSpacing)
	if got := plis.Load(); got != 2 {
		t.Fatalf("%d keyframes pedidos por dois pedidos seguidos, esperado 2: um na hora e um no fim do intervalo", got)
	}
}

// countPLIs conta os keyframes que o SFU pede a quem publica.
func countPLIs(pub *publication) *atomic.Int64 {
	count := &atomic.Int64{}
	go func() {
		for {
			packets, _, err := pub.transceiver.Sender().ReadRTCP()
			if err != nil {
				return
			}
			for _, packet := range packets {
				if _, ok := packet.(*rtcp.PictureLossIndication); ok {
					count.Add(1)
				}
			}
		}
	}()
	return count
}

// Um offer que só o pion recusa volta como voice-invalid-sdp: com
// voice-not-found o cliente continuaria esperando o voice_answer.
func TestRefusedOfferSaysSo(t *testing.T) {
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	offer, err := a.pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	var kept []string
	for line := range strings.SplitSeq(offer.SDP, "\r\n") {
		if !strings.HasPrefix(line, "a=ice-ufrag:") {
			kept = append(kept, line)
		}
	}
	if err := h.m.ClientOffer(h.channel, a.userID, a.clientID, strings.Join(kept, "\r\n")); err != nil {
		t.Fatalf("ClientOffer: %v", err)
	}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case event := <-a.events:
			refused, ok := event.(VoiceError)
			if !ok {
				continue
			}
			if refused.Code != CodeVoiceInvalidSDP || refused.Message != ErrVoiceInvalidSDP.Error() {
				t.Fatalf("erro = %+v, esperado %s", refused, CodeVoiceInvalidSDP)
			}
			return
		case <-timeout:
			t.Fatal("o offer recusado ficou sem resposta")
		}
	}
}
