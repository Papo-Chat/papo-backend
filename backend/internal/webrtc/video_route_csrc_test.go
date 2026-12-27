package webrtc

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"papo/internal/config"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func TestVideoRouteCSRCUniqueAcrossSlotsAndRebinds(t *testing.T) {
	m := testManager(t, nil)
	m.signaler.SendToClient = func(string, any) {}

	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel", peers: make(map[string]*Peer)}
	sub := newPeer(m, room, "sub", "sub-client")
	defer sub.close()
	sub.videoSlots = []*slot{
		{peer: sub, local: mustVideoTrack(t, "papo-video-0")},
		{peer: sub, local: mustVideoTrack(t, "papo-video-1")},
	}

	pubA := cameraPublisher(t, m, room, "user-a")
	pubB := cameraPublisher(t, m, room, "user-b")
	defer pubA.close()
	defer pubB.close()

	seen := make(map[uint32]string)
	record := func(label string, id uint32) {
		t.Helper()
		if id == 0 {
			t.Fatalf("%s: rtp_route_id = 0", label)
		}
		if prev, dup := seen[id]; dup {
			t.Fatalf("%s: colisão de CSRC %#x (já usado em %s)", label, id, prev)
		}
		seen[id] = label
	}

	if err := sub.assignSlot(pubA, "video"); err != nil {
		t.Fatalf("assign A: %v", err)
	}
	if err := sub.assignSlot(pubB, "video"); err != nil {
		t.Fatalf("assign B: %v", err)
	}
	sub.mu.Lock()
	idA1 := sub.videoSlots[0].fwd.routeID
	idB1 := sub.videoSlots[1].fwd.routeID
	sub.mu.Unlock()
	record("slot0:A#1", idA1)
	record("slot1:B#1", idB1)

	// Reassign no mesmo slot para o mesmo publisher (ex.: troca de track).
	if err := sub.assignSlot(pubA, "video"); err != nil {
		t.Fatalf("rebind A: %v", err)
	}
	sub.mu.Lock()
	idA2 := sub.videoSlots[0].fwd.routeID
	sub.mu.Unlock()
	record("slot0:A#2", idA2)

	// Libera slot 0 e atribui de volta a A (A -> vazio -> A).
	sub.releaseSlot("user-a", "video")
	if err := sub.assignSlot(pubA, "video"); err != nil {
		t.Fatalf("re-assign A: %v", err)
	}
	sub.mu.Lock()
	idA3 := sub.videoSlots[0].fwd.routeID
	sub.mu.Unlock()
	record("slot0:A#3", idA3)
}

func TestVideoRouteCSRCSkipsKnownSSRCs(t *testing.T) {
	m := testManager(t, nil)
	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel"}
	p := newPeer(m, room, "sub", "sub-client")
	defer p.close()

	p.mu.Lock()
	defer p.mu.Unlock()

	p.routeCSRCNext = 0xFFFFFFFE
	p.audioSSRC = 1
	p.remoteSSRCs = map[uint32]struct{}{2: {}}
	p.videoSlots = []*slot{{ssrc: 3}}
	p.audioSlots = []*slot{{ssrc: 4}}
	p.screenAudioSlots = []*slot{{ssrc: 5}}

	// Próximo após 0xFFFFFFFE é 0xFFFFFFFF (livre).
	if got := p.nextVideoRouteCSRCLocked(); got != 0xFFFFFFFF {
		t.Fatalf("primeiro CSRC = %#x, esperado 0xFFFFFFFF", got)
	}
	// Depois dá wrap para 0 (ignorado), 1..5 (SSRCs conhecidos, ignorados) e
	// cai em 6.
	if got := p.nextVideoRouteCSRCLocked(); got != 6 {
		t.Fatalf("CSRC após wrap + SSRCs = %#x, esperado 6", got)
	}
}

func TestVideoRouteCSRCExhaustionFailsClosed(t *testing.T) {
	m := testManager(t, nil)
	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel"}
	p := newPeer(m, room, "sub", "sub-client")
	defer p.close()

	p.mu.Lock()
	p.routeCSRCUsed = ^uint32(0)
	got := p.nextVideoRouteCSRCLocked()
	p.mu.Unlock()

	if got != 0 {
		t.Fatalf("CSRC após exaustão = %#x, esperado 0", got)
	}

	fwd := &forwarder{
		slot: &slot{peer: p, local: mustVideoTrack(t, "papo-video-0")},
		kind: "video",
	}
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 1}}
	if err := fwd.writeRTP(pkt); !errors.Is(err, errVideoRouteIDsExhausted) {
		t.Fatalf("writeRTP exaurido = %v, esperado errVideoRouteIDsExhausted", err)
	}
}

func TestDelayedForwarderWriteKeepsOldCSRC(t *testing.T) {
	m := testManager(t, nil)
	m.signaler.SendToClient = func(string, any) {}
	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel", peers: make(map[string]*Peer)}

	sub := newPeer(m, room, "sub", "sub-client")
	defer sub.close()
	s := &slot{peer: sub, local: mustVideoTrack(t, "papo-video-0")}
	sub.videoSlots = []*slot{s}

	pubA := cameraPublisher(t, m, room, "user-a")
	pubB := cameraPublisher(t, m, room, "user-b")
	defer pubA.close()
	defer pubB.close()

	sub.mu.Lock()
	s.assignWithFanout(pubA, "video", pubA.videoTrack, pubA.fanouts["video"])
	fwdA := s.fwd
	csrcA := fwdA.routeID

	// Substitui por B antes de uma escrita atrasada de fwdA.
	s.assignWithFanout(pubB, "video", pubB.videoTrack, pubB.fanouts["video"])
	fwdB := s.fwd
	csrcB := fwdB.routeID
	sub.mu.Unlock()

	if csrcA == 0 || csrcB == 0 || csrcA == csrcB {
		t.Fatalf("CSRCs inválidos: A=%#x B=%#x", csrcA, csrcB)
	}

	// Simula pacote atrasado de fwdA já traduzido antes da troca e pacote novo
	// de fwdB: ambos aplicam seu próprio CSRC imutável e removem extensões
	// herdadas do publisher.
	oldPkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: 10,
		},
		Payload: []byte{0x10},
	}
	if err := oldPkt.SetExtension(5, []byte{1, 2}); err != nil {
		t.Fatalf("SetExtension: %v", err)
	}
	newPkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: 11,
		},
		Payload: []byte{0x20},
	}

	_ = fwdA.writeRTP(oldPkt)
	_ = fwdB.writeRTP(newPkt)

	if len(oldPkt.CSRC) != 1 || oldPkt.CSRC[0] != csrcA {
		t.Fatalf("pacote atrasado de A: CSRC = %v, esperado [%#x]", oldPkt.CSRC, csrcA)
	}
	if oldPkt.Extension || len(oldPkt.Extensions) != 0 {
		t.Fatalf("pacote atrasado de A manteve extensões do publisher: %#v", oldPkt.Extensions)
	}
	if len(newPkt.CSRC) != 1 || newPkt.CSRC[0] != csrcB {
		t.Fatalf("pacote novo de B: CSRC = %v, esperado [%#x]", newPkt.CSRC, csrcB)
	}
}

func TestAudioAndVideoRouteSnapshotsDecoupled(t *testing.T) {
	events := make(chan any, 8)
	m := testManager(t, nil)
	m.signaler.SendToClient = func(_ string, ev any) { events <- ev }

	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel", peers: make(map[string]*Peer)}
	sub := newPeer(m, room, "sub", "sub-client")
	defer sub.close()
	sub.audioSlots = []*slot{{peer: sub, local: mustAudioTrack(t, "papo-audio-0")}}
	sub.videoSlots = []*slot{{peer: sub, local: mustVideoTrack(t, "papo-video-0")}}

	pub := cameraPublisher(t, m, room, "pub")
	defer pub.close()
	audioTrack := &webrtc.TrackRemote{}
	pub.mu.Lock()
	pub.audioTrack = audioTrack
	pub.audioMID = "0"
	pub.activeMidRole["0"] = roleAudio
	pub.fanouts["audio"] = startedFanout(audioTrack)
	pub.mu.Unlock()

	drain := func() []any {
		var out []any
		for {
			select {
			case ev := <-events:
				out = append(out, ev)
			default:
				return out
			}
		}
	}

	// Mudar áudio só emite voice_audio_routes.
	sub.setAudioSet(0, []string{"pub"}, []*Peer{pub}, []*webrtc.TrackRemote{audioTrack})
	evs := drain()
	if len(evs) != 1 {
		t.Fatalf("setAudioSet emitiu %d eventos (%#v), esperado 1", len(evs), evs)
	}
	audio1, ok := evs[0].(VoiceAudioRoutes)
	if !ok || audio1.Revision != 1 || len(audio1.Routes) != 1 {
		t.Fatalf("esperado VoiceAudioRoutes rev=1, veio %#v", evs[0])
	}

	// Mudar vídeo só emite voice_video_routes.
	if err := sub.assignSlot(pub, "video"); err != nil {
		t.Fatalf("assignSlot video: %v", err)
	}
	evs = drain()
	if len(evs) != 1 {
		t.Fatalf("assignSlot video emitiu %d eventos (%#v), esperado 1", len(evs), evs)
	}
	video2, ok := evs[0].(VoiceVideoRoutes)
	if !ok || video2.Revision != 2 || len(video2.Routes) != 1 {
		t.Fatalf("esperado VoiceVideoRoutes rev=2, veio %#v", evs[0])
	}

	// releaseAllFrom limpa ambos os domínios com revisions estritamente crescentes.
	sub.releaseAllFrom(pub)
	evs = drain()
	if len(evs) != 2 {
		t.Fatalf("releaseAllFrom emitiu %d eventos (%#v), esperado 2", len(evs), evs)
	}
	audio3, ok := evs[0].(VoiceAudioRoutes)
	if !ok || audio3.Revision != 3 || len(audio3.Routes) != 0 {
		t.Fatalf("esperado VoiceAudioRoutes vazio rev=3, veio %#v", evs[0])
	}
	video4, ok := evs[1].(VoiceVideoRoutes)
	if !ok || video4.Revision != 4 || len(video4.Routes) != 0 {
		t.Fatalf("esperado VoiceVideoRoutes vazio rev=4, veio %#v", evs[1])
	}
}

func TestCollectOfferSSRCsAndRemoteCollisionRotatesActiveVideoSlot(t *testing.T) {
	rawSDP := strings.Join([]string{
		"v=0",
		"o=- 1 2 IN IP4 127.0.0.1",
		"s=-",
		"t=0 0",
		"m=audio 9 UDP/TLS/RTP/SAVPF 111",
		"c=IN IP4 0.0.0.0",
		"a=mid:0",
		"a=ssrc:111111 cname:test",
		"a=ssrc:111111 msid:s a",
		"m=video 9 UDP/TLS/RTP/SAVPF 96",
		"c=IN IP4 0.0.0.0",
		"a=mid:1",
		"a=ssrc:222222 cname:test",
		"a=ssrc:333333 cname:rtx",
	}, "\r\n") + "\r\n"

	parsed := collectOfferSSRCs(rawSDP)
	gotSet := make(map[uint32]bool)
	for _, id := range parsed {
		gotSet[id] = true
	}
	for _, want := range []uint32{111111, 222222, 333333} {
		if !gotSet[want] {
			t.Fatalf("collectOfferSSRCs omitiu %d: %v", want, parsed)
		}
	}

	m := testManager(t, nil)
	m.signaler.SendToClient = func(string, any) {}
	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel", peers: make(map[string]*Peer)}

	sub := newPeer(m, room, "sub", "sub-client")
	defer sub.close()
	sub.videoSlots = []*slot{
		{peer: sub, local: mustVideoTrack(t, "papo-video-0")},
		{peer: sub, local: mustVideoTrack(t, "papo-video-1")},
	}

	pubA := cameraPublisher(t, m, room, "user-a")
	pubB := cameraPublisher(t, m, room, "user-b")
	defer pubA.close()
	defer pubB.close()

	if err := sub.assignSlot(pubA, "video"); err != nil {
		t.Fatalf("assign A: %v", err)
	}
	if err := sub.assignSlot(pubB, "video"); err != nil {
		t.Fatalf("assign B: %v", err)
	}

	sub.mu.Lock()
	csrcA := sub.videoSlots[0].fwd.routeID
	csrcB := sub.videoSlots[1].fwd.routeID
	sub.mu.Unlock()

	// Simula o cliente introduzindo um SSRC de entrada igual ao CSRC ativo do
	// slot 0 (pubA). Só o slot 0 deve rotacionar; o slot 1 (pubB) permanece
	// intacto.
	updates, plis := sub.replaceOfferSSRCs([]uint32{csrcA})
	if len(updates) != 1 {
		t.Fatalf("updates = %#v, esperado 1 voice_video_routes", updates)
	}
	routesEvent, ok := updates[0].(VoiceVideoRoutes)
	if !ok || len(routesEvent.Routes) != 2 {
		t.Fatalf("evento de rotação = %#v", updates[0])
	}
	if routesEvent.Routes[0].RTPRouteID == csrcA || routesEvent.Routes[0].RTPRouteID == 0 {
		t.Fatalf("slot 0 não rotacionou após colisão com %#x: %#v", csrcA, routesEvent.Routes[0])
	}
	if routesEvent.Routes[1].RTPRouteID != csrcB {
		t.Fatalf("slot 1 (não colidente) mudou de %#x para %#x", csrcB, routesEvent.Routes[1].RTPRouteID)
	}
	if len(plis) != 1 || plis[0].owner != pubA || plis[0].fanout.track != pubA.videoTrack {
		t.Fatalf("alvos de PLI = %#v, esperado apenas pubA", plis)
	}

	// O SSRC colidente fica registrado em remoteSSRCs para não ser reemitido.
	sub.mu.Lock()
	if !sub.usesSSRCLocked(csrcA) {
		sub.mu.Unlock()
		t.Fatalf("SSRC remoto %#x não ficou reservado em remoteSSRCs", csrcA)
	}
	sub.mu.Unlock()
}

func TestOfferSSRCsBoundedAcrossRepeatedOffers(t *testing.T) {
	// Ignora m-lines recvonly/inactive e limita um único offer a maxOfferSSRCs.
	var sb strings.Builder
	sb.WriteString("v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n")
	sb.WriteString("m=video 9 UDP/TLS/RTP/SAVPF 96\r\nc=IN IP4 0.0.0.0\r\na=mid:0\r\na=recvonly\r\n")
	sb.WriteString("a=ssrc:999999 cname:ignored\r\n")
	sb.WriteString("m=video 9 UDP/TLS/RTP/SAVPF 96\r\nc=IN IP4 0.0.0.0\r\na=mid:1\r\na=sendonly\r\n")
	for i := uint32(1); i <= maxOfferSSRCs+40; i++ {
		fmt.Fprintf(&sb, "a=ssrc:%d cname:pub\r\n", i)
	}

	parsed := collectOfferSSRCs(sb.String())
	if len(parsed) != maxOfferSSRCs {
		t.Fatalf("len(collectOfferSSRCs) = %d, esperado teto %d", len(parsed), maxOfferSSRCs)
	}
	for _, id := range parsed {
		if id == 999999 {
			t.Fatal("collectOfferSSRCs incluiu SSRC de m-line recvonly")
		}
	}

	// Offers repetidos com SSRCs arbitrários substituem o conjunto sem crescer.
	m := testManager(t, nil)
	room := &Room{m: m, events: &eventQueue{}, channelID: "voice-channel"}
	p := newPeer(m, room, "sub", "sub-client")
	defer p.close()

	for round := uint32(0); round < 200; round++ {
		base := round*1000 + 1
		p.replaceOfferSSRCs([]uint32{base, base + 1, base + 2})
	}
	p.mu.Lock()
	gotLen := len(p.remoteSSRCs)
	hasLatest := p.usesSSRCLocked(199*1000 + 1)
	hasStale := p.usesSSRCLocked(1)
	p.mu.Unlock()

	if gotLen != 3 {
		t.Fatalf("len(remoteSSRCs) após 200 offers = %d, esperado 3", gotLen)
	}
	if !hasLatest || hasStale {
		t.Fatalf("estado de remoteSSRCs inesperado: hasLatest=%v hasStale=%v", hasLatest, hasStale)
	}
}

// dropSeqOnceInterceptor descarta exatamente a primeira transmissão de um SSN
// na saída (após o NACK responder ter gravado o pacote no cache), forçando uma
// retransmissão RTCP NACK real ponta a ponta sem violar a janela anti-replay
// do SRTP.
type dropSeqOnceInterceptor struct {
	interceptor.NoOp
	target uint16
	mu     sync.Mutex
	drops  int
}

func (d *dropSeqOnceInterceptor) BindLocalStream(
	_ *interceptor.StreamInfo,
	writer interceptor.RTPWriter,
) interceptor.RTPWriter {
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attrs interceptor.Attributes) (int, error) {
		if header.SequenceNumber == d.target {
			d.mu.Lock()
			first := d.drops == 0
			if first {
				d.drops++
			}
			d.mu.Unlock()
			if first {
				return len(payload), nil
			}
		}
		return writer.Write(header, payload, attrs)
	})
}

type dropSeqOnceFactory struct {
	inst *dropSeqOnceInterceptor
}

func (f *dropSeqOnceFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	return f.inst, nil
}

// TestVideoRouteCSRCPreservedThroughDefaultInterceptorsAndNACK verifica em uma
// PeerConnection real do Pion com RegisterDefaultInterceptors (NACK responder,
// NACK generator e TWCC) que:
//   - forwarder.writeRTP preserva CC=1 e CSRC[0]==routeID na ponta receptora;
//   - o overhead no fio é exatamente 4 bytes (1 CSRC, sem extensão customizada);
//   - um pacote descartado na primeira transmissão é recuperado via RTCP NACK
//     real e preserva exatamente o mesmo CSRC[0].
func TestVideoRouteCSRCPreservedThroughDefaultInterceptorsAndNACK(t *testing.T) {
	dropper := &dropSeqOnceInterceptor{target: 205}

	newAPI := func(withDropper bool) *webrtc.API {
		me := &webrtc.MediaEngine{}
		if err := me.RegisterDefaultCodecs(); err != nil {
			t.Fatalf("RegisterDefaultCodecs: %v", err)
		}
		ir := &interceptor.Registry{}
		// Pion encadeia BindLocalStream de trás para frente: o interceptor
		// adicionado primeiro fica mais próximo da rede (após o NACK responder
		// gravar o pacote no cache), permitindo descartar apenas a 1ª tentativa.
		if withDropper {
			ir.Add(&dropSeqOnceFactory{inst: dropper})
		}
		if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
			t.Fatalf("RegisterDefaultInterceptors: %v", err)
		}
		return webrtc.NewAPI(
			webrtc.WithMediaEngine(me),
			webrtc.WithInterceptorRegistry(ir),
		)
	}

	serverPC, err := newAPI(true).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("serverPC: %v", err)
	}
	defer serverPC.Close()

	clientPC, err := newAPI(false).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("clientPC: %v", err)
	}
	defer clientPC.Close()

	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	localTrack, err := webrtc.NewTrackLocalStaticRTP(vp8, "papo-video-0", "papo-video")
	if err != nil {
		t.Fatalf("NewTrackLocalStaticRTP: %v", err)
	}
	sender, err := serverPC.AddTrack(localTrack)
	if err != nil {
		t.Fatalf("AddTrack: %v", err)
	}

	const expectedCSRC uint32 = 0x42A1B2C3
	fwd := &forwarder{
		slot:      &slot{local: localTrack, sender: sender},
		kind:      "video",
		routeID:   expectedCSRC,
		routeCSRC: []uint32{expectedCSRC},
	}

	firstGot := make(chan rtp.Packet, 1)
	rtxGot := make(chan rtp.Packet, 1)

	clientPC.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			select {
			case firstGot <- *pkt:
			default:
			}
			if pkt.SequenceNumber == dropper.target {
				select {
				case rtxGot <- *pkt:
				default:
				}
			}
		}
	})

	connectPCs(t, serverPC, clientPC)

	// Mantém o RTCP reader do sender ativo para o NACK responder processar o
	// pedido de retransmissão gerado pelo clientPC.
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()

	// Envia pacotes 200..220; o 205 é descartado na primeira transmissão e
	// recuperado pelo NACK generator/responder do Pion.
	vp8Keyframe := []byte{0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x10, 0x00, 0x10, 0x00}
	for seq := uint16(200); seq <= 220; seq++ {
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: seq,
				Timestamp:      90000 + uint32(seq-200)*3000,
				Marker:         true,
			},
			Payload: vp8Keyframe,
		}
		if err := fwd.writeRTP(pkt); err != nil {
			t.Fatalf("writeRTP(%d): %v", seq, err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	var first rtp.Packet
	select {
	case first = <-firstGot:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout esperando primeiro pacote RTP no subscriber")
	}

	if len(first.CSRC) != 1 || first.CSRC[0] != expectedCSRC {
		t.Fatalf("primeiro pacote CSRC = %v, esperado [%#x]", first.CSRC, expectedCSRC)
	}
	// Verifica overhead exato do CSRC: cabeçalho sem CSRC (12B) + 1 CSRC (4B) = +4B.
	bare := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 1, Timestamp: 1, SSRC: 1},
		Payload: vp8Keyframe,
	}
	withCSRC := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 1, Timestamp: 1, SSRC: 1, CSRC: []uint32{expectedCSRC}},
		Payload: vp8Keyframe,
	}
	bareRaw, err := bare.Marshal()
	if err != nil {
		t.Fatalf("Marshal bare: %v", err)
	}
	csrcRaw, err := withCSRC.Marshal()
	if err != nil {
		t.Fatalf("Marshal withCSRC: %v", err)
	}
	if diff := len(csrcRaw) - len(bareRaw); diff != 4 {
		t.Fatalf("overhead de 1 CSRC = %d bytes, esperado exatamente 4", diff)
	}

	select {
	case rtx := <-rtxGot:
		if len(rtx.CSRC) != 1 || rtx.CSRC[0] != expectedCSRC {
			t.Fatalf("pacote retransmitido via NACK: CSRC = %v, esperado [%#x]", rtx.CSRC, expectedCSRC)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout esperando retransmissão NACK do pacote %d (drops=%d)", dropper.target, dropper.drops)
	}
}

// TestLiveOfferSSRCCollisionRotatesActiveVideoSlotCSRC reproduz em um par real
// de PeerConnections (SFU Peer + cliente Pion) uma renegociação onde o cliente
// introduz um a=ssrc:<id> exatamente igual ao CSRC ativo de um slot de vídeo.
// Garante que o SFU rotaciona o slot para um CSRC disjunto, emite um novo
// voice_video_routes e mantém o número de m-lines estável.
func TestLiveOfferSSRCCollisionRotatesActiveVideoSlotCSRC(t *testing.T) {
	events := make(chan any, 32)
	cfg := &config.Config{
		VoiceVideoCodec:         "vp8",
		VoiceVideoSlots:         2,
		VoiceAudioSlots:         1,
		VoiceScreenAudioSlots:   0,
		VoiceMaxRoomPeers:       10,
		VoiceMaxRoomsPerUser:    1,
		VoiceSignalRateLimit:    100,
		VoiceSignalRateBurst:    100,
		VoiceSubscribeRateLimit: 100,
		VoiceSubscribeRateBurst: 100,
		VoiceRoomCleanupGrace:   time.Hour,
	}
	m := testManager(t, cfg)
	api, err := newSharedAPI(cfg, m)
	if err != nil {
		t.Fatalf("newSharedAPI: %v", err)
	}
	m.api = api
	m.signaler.SendToClient = func(_ string, ev any) { events <- ev }
	defer m.Shutdown()

	if err := m.Join("voice-channel", "sub", "sub-client", ReceiveSlotsRequest{}); err != nil {
		t.Fatalf("Join: %v", err)
	}
	room := m.getRoom("voice-channel")
	sub := room.peer("sub")

	clientPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("clientPC: %v", err)
	}
	defer clientPC.Close()

	// 1 áudio sendrecv + 2 vídeos recvonly (slots) + 1 vídeo inactive (futuro upload).
	audioLocal, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"mic", "client",
	)
	if err != nil {
		t.Fatalf("audioLocal: %v", err)
	}
	if _, err := clientPC.AddTransceiverFromTrack(audioLocal, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendrecv}); err != nil {
		t.Fatalf("AddTransceiver audio: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := clientPC.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatalf("AddTransceiver video recv %d: %v", i, err)
		}
	}
	camTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"cam", "client",
	)
	if err != nil {
		t.Fatalf("camTrack: %v", err)
	}
	if _, err := clientPC.AddTransceiverFromTrack(camTrack, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
		t.Fatalf("AddTransceiver cam: %v", err)
	}

	offer1, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer 1: %v", err)
	}
	if err := clientPC.SetLocalDescription(offer1); err != nil {
		t.Fatalf("SetLocalDescription 1: %v", err)
	}
	if err := sub.handleOffer("sub-client", offer1.SDP, true, false); err != nil {
		t.Fatalf("sub.handleOffer 1: %v", err)
	}

	waitAnswer := func() VoiceAnswer {
		t.Helper()
		for {
			select {
			case raw := <-events:
				if ans, ok := raw.(VoiceAnswer); ok {
					return ans
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timeout esperando VoiceAnswer")
			}
		}
	}

	ans1 := waitAnswer()
	if err := clientPC.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans1.SDP}); err != nil {
		t.Fatalf("SetRemoteDescription 1: %v", err)
	}
	mlines1 := strings.Count(ans1.SDP, "\nm=")

	// Atribui pubA ao slot 0 de vídeo.
	pubA := cameraPublisher(t, m, room, "user-a")
	defer pubA.close()
	if err := sub.assignSlot(pubA, "video"); err != nil {
		t.Fatalf("assignSlot: %v", err)
	}

	var initialRoute VoiceVideoRoutes
	for {
		select {
		case raw := <-events:
			if ev, ok := raw.(VoiceVideoRoutes); ok {
				initialRoute = ev
				goto gotInitial
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timeout esperando voice_video_routes inicial")
		}
	}
gotInitial:
	if len(initialRoute.Routes) != 1 || initialRoute.Routes[0].RTPRouteID == 0 {
		t.Fatalf("rota inicial inválida: %#v", initialRoute)
	}
	activeCSRC := initialRoute.Routes[0].RTPRouteID

	// Renegociação: cliente envia novo offer com o mesmo número de m-lines,
	// introduzindo um a=ssrc:<activeCSRC> deliberadamente colidente com o CSRC
	// ativo do slot 0.
	offer2, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer 2: %v", err)
	}
	if err := clientPC.SetLocalDescription(offer2); err != nil {
		t.Fatalf("SetLocalDescription 2: %v", err)
	}

	// Substitui o primeiro SSRC do m-line da câmera pelo activeCSRC para
	// simular a colisão exata no SDP recebido pelo SFU.
	collidingSDP := replaceLastVideoSSRC(t, offer2.SDP, activeCSRC)
	if err := sub.handleOffer("sub-client", collidingSDP, true, false); err != nil {
		t.Fatalf("sub.handleOffer 2: %v", err)
	}

	var (
		ans2    VoiceAnswer
		gotAns2 bool
		rotated VoiceVideoRoutes
		gotRot  bool
	)
	deadline := time.After(2 * time.Second)
	for !gotAns2 || !gotRot {
		select {
		case raw := <-events:
			switch ev := raw.(type) {
			case VoiceAnswer:
				ans2 = ev
				gotAns2 = true
			case VoiceVideoRoutes:
				rotated = ev
				gotRot = true
			}
		case <-deadline:
			t.Fatalf("timeout após colisão: gotAns2=%v gotRot=%v", gotAns2, gotRot)
		}
	}

	if mlines2 := strings.Count(ans2.SDP, "\nm="); mlines2 != mlines1 {
		t.Fatalf("número de m-lines mudou: %d -> %d", mlines1, mlines2)
	}
	if len(rotated.Routes) != 1 {
		t.Fatalf("rotas após colisão = %#v", rotated)
	}
	if rotated.Routes[0].RTPRouteID == activeCSRC || rotated.Routes[0].RTPRouteID == 0 {
		t.Fatalf("CSRC não rotacionou após offer colidente (%#x): %#v", activeCSRC, rotated.Routes[0])
	}
	if rotated.Revision <= initialRoute.Revision {
		t.Fatalf("revision não avançou: %d -> %d", initialRoute.Revision, rotated.Revision)
	}
}

func replaceLastVideoSSRC(t *testing.T, raw string, target uint32) string {
	t.Helper()
	lines := strings.Split(raw, "\r\n")
	lastVideo := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "m=video ") {
			lastVideo = i
		}
	}
	if lastVideo < 0 {
		t.Fatal("SDP sem m=video")
	}
	var oldSSRC string
	for i := lastVideo + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "m=") {
			break
		}
		if strings.HasPrefix(lines[i], "a=ssrc:") {
			rest := strings.TrimPrefix(lines[i], "a=ssrc:")
			head, _, _ := strings.Cut(rest, " ")
			if oldSSRC == "" {
				oldSSRC = head
			}
			if head == oldSSRC {
				lines[i] = strings.Replace(lines[i], "a=ssrc:"+oldSSRC, fmt.Sprintf("a=ssrc:%d", target), 1)
			}
		}
	}
	if oldSSRC == "" {
		t.Fatalf("m=video final sem a=ssrc: no offer:\n%s", raw)
	}
	return strings.Join(lines, "\r\n")
}

func BenchmarkForwarderWriteRTP(b *testing.B) {
	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	local, err := webrtc.NewTrackLocalStaticRTP(vp8, "papo-video-0", "papo-video")
	if err != nil {
		b.Fatalf("NewTrackLocalStaticRTP: %v", err)
	}
	fwd := &forwarder{
		slot:      &slot{local: local},
		kind:      "video",
		routeID:   0x12345678,
		routeCSRC: []uint32{0x12345678},
	}
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: 1,
			Timestamp:      90000,
		},
		Payload: make([]byte, 1000),
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pkt.SequenceNumber = uint16(i)
		_ = fwd.writeRTP(pkt)
	}
}
