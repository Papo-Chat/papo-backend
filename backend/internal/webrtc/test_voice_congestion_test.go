package webrtc

import (
	"encoding/binary"
	"math"
	"math/rand"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// simLink simula, em tempo virtual, o link de um participante: uma fila com taxa
// e tamanho limitados, perda e jitter, e o feedback TWCC a cada 100 ms.
type simLink struct {
	t      *testing.T
	d      *downlink
	now    time.Time
	bps    float64 // 0 = sem limite
	buffer time.Duration
	loss   float64
	jitter time.Duration
	route  time.Duration // só de ida, sem fila
	rng    *rand.Rand

	voice   *outStream
	voiceOn bool
	videos  []*simVideo
	free    time.Time
	base    uint16 // primeiro número ainda sem feedback
	fates   map[uint16]time.Time
	steps   int

	voiceDelay []time.Duration // desde o último reset
	resent     int
}

type simVideo struct {
	fwd     *forwarder
	stream  *outStream
	bps     float64
	key     bool // manda um keyframe no próximo frame
	ssn     uint16
	pending float64
}

func newSimLink(t *testing.T, bps float64, buffer time.Duration) *simLink {
	d := newDownlink()
	return &simLink{
		t: t, d: d, now: d.start.Add(time.Second), bps: bps, buffer: buffer,
		rng: rand.New(rand.NewSource(1)), voice: &outStream{numbered: true}, voiceOn: true, route: 25 * time.Millisecond,
		fates: make(map[uint16]time.Time),
	}
}

func (l *simLink) watch(kind string, bps float64) *simVideo {
	fan := newFanout(nil)
	v := &simVideo{bps: bps, key: true, fwd: &forwarder{kind: kind, fanout: fan, routeID: uint32(len(l.videos) + 1)}}
	v.setRate(bps)
	ssrc := uint32(100 + len(l.videos))
	l.d.add(v.fwd, ssrc)
	v.stream = l.d.streams[ssrc]
	v.stream.video, v.stream.numbered = true, true
	l.videos = append(l.videos, v)
	return v
}

func (v *simVideo) setRate(bps float64) {
	v.bps = bps
	v.fwd.fanout.rate.Store(math.Float64bits(bps / 8))
}

func (l *simLink) send(stream *outStream, ssn uint16, size int) bool {
	seq, ok := l.d.stamp(stream, ssn, size, l.now)
	if !ok {
		return false
	}
	at := time.Time{} // perdido
	if l.free.Before(l.now) {
		l.free = l.now
	}
	if (l.bps == 0 || l.free.Sub(l.now) <= l.buffer) && l.rng.Float64() >= l.loss {
		if l.bps > 0 {
			l.free = l.free.Add(time.Duration(float64(size) * 8 / l.bps * float64(time.Second)))
		}
		at = l.free.Add(l.route + time.Duration(l.rng.Int63n(int64(l.jitter)+1)))
	}
	l.fates[seq] = at
	if stream == l.voice && !at.IsZero() {
		l.voiceDelay = append(l.voiceDelay, at.Sub(l.now))
	}
	return true
}

// run avança o tempo em passos de 10 ms.
func (l *simLink) run(duration time.Duration) {
	for end := l.now.Add(duration); l.now.Before(end); l.now = l.now.Add(10 * time.Millisecond) {
		l.steps++
		if l.voiceOn && l.steps%2 == 0 {
			l.send(l.voice, uint16(l.steps), 160)
		}
		for _, v := range l.videos {
			if v.fwd.paused.Load() {
				v.key, v.pending = true, 0
				continue
			}
			if l.steps%3 == 0 {
				size := v.bps / 8 * 0.03
				if v.key { // 8 frames de uma vez
					v.key = false
					size *= 8
				}
				v.pending += size
			}
			// O publisher espalha a rajada a 2,5 vezes a taxa.
			for budget := v.bps / 8 * 0.01 * 2.5; v.pending > 0 && budget > 0; budget -= 1200 {
				v.ssn++
				l.send(v.stream, v.ssn, 1200)
				v.pending -= 1200
			}
		}
		if l.steps%10 == 0 {
			if report := l.feedback(); report != nil {
				l.d.onFeedback(report, l.now)
			}
		}
		if l.steps%100 == 0 {
			l.d.tick(l.now)
		}
	}
}

// feedback relata os pacotes até o último que já chegou.
func (l *simLink) feedback() *rtcp.TransportLayerCC {
	last, any := l.base, false
	for seq := l.base; seq != l.d.nextSeq; seq++ {
		if at := l.fates[seq]; !at.IsZero() && !at.After(l.now) {
			last, any = seq, true
		}
	}
	if !any {
		return nil
	}
	report := &rtcp.TransportLayerCC{BaseSequenceNumber: l.base, PacketStatusCount: last - l.base + 1}
	clock := int64(0)
	for seq := l.base; seq != last+1; seq++ {
		at := l.fates[seq]
		delete(l.fates, seq)
		symbol := uint16(rtcp.TypeTCCPacketNotReceived)
		if !at.IsZero() {
			symbol = rtcp.TypeTCCPacketReceivedSmallDelta
			arrival := at.Sub(l.d.start).Microseconds() + 7_000_000 // o relógio do cliente é outro
			if report.RecvDeltas == nil {
				report.ReferenceTime = uint32(arrival / 64_000)
				clock = arrival / 64_000 * 64_000
			}
			report.RecvDeltas = append(report.RecvDeltas, &rtcp.RecvDelta{Type: symbol, Delta: arrival - clock})
			clock = arrival
		}
		report.PacketChunks = append(report.PacketChunks, &rtcp.RunLengthChunk{PacketStatusSymbol: symbol, RunLength: 1})
	}
	l.base = last + 1
	return report
}

func (l *simLink) paused() []bool {
	out := make([]bool, len(l.videos))
	for i, v := range l.videos {
		out[i] = v.fwd.paused.Load()
	}
	return out
}

func (l *simLink) expect(when string, want ...bool) {
	l.t.Helper()
	if got := l.paused(); !slices.Equal(got, want) {
		l.t.Fatalf("%s: pausados = %v, esperado %v", when, got, want)
	}
}

// worstVoice é o maior atraso da voz desde a última chamada.
func (l *simLink) worstVoice() time.Duration {
	worst := time.Duration(0)
	for _, d := range l.voiceDelay {
		worst = max(worst, d)
	}
	l.voiceDelay = nil
	return worst
}

const mbps = 1_000_000

// Um vídeo que não cabe para em cerca de um segundo, qualquer que seja o
// tamanho da fila do roteador, e a voz volta ao normal.
func TestVideoThatDoesNotFitIsPaused(t *testing.T) {
	for name, tc := range map[string]struct {
		link, video float64
		buffer      time.Duration
	}{
		"fila comum":    {1.5 * mbps, 2.5 * mbps, 300 * time.Millisecond},
		"fila longa":    {1.5 * mbps, 2.5 * mbps, 3 * time.Second},
		"fila curta":    {1.5 * mbps, 2.5 * mbps, 40 * time.Millisecond},
		"passa por 15%": {2.2 * mbps, 2.5 * mbps, 300 * time.Millisecond},
		"muito acima":   {1.5 * mbps, 8 * mbps, 300 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			l := newSimLink(t, tc.link, tc.buffer)
			l.run(3 * time.Second)
			l.watch("screen", tc.video)
			l.run(1500 * time.Millisecond)
			l.expect("1,5 s depois de assinar", true)
			l.run(2 * time.Second)
			l.worstVoice()
			l.run(time.Second)
			if worst := l.worstVoice(); worst > 40*time.Millisecond {
				t.Fatalf("a voz ainda chega %v depois com o vídeo pausado", worst)
			}
		})
	}
}

// O que não é culpa do vídeo não o pausa.
func TestVideoThatFitsIsNotPaused(t *testing.T) {
	for name, tc := range map[string]struct {
		link, video, loss float64
		buffer, jitter    time.Duration
	}{
		"rápido":                  {0, 8 * mbps, 0, 0, 0},
		"keyframe num link justo": {1.5 * mbps, 1 * mbps, 0, 300 * time.Millisecond, 0},
		"jitter de Wi-Fi":         {30 * mbps, 2.5 * mbps, 0, 300 * time.Millisecond, 150 * time.Millisecond},
		"perda de 10%":            {0, 2.5 * mbps, 0.10, 0, 0},
		"perda de 30%":            {0, 2.5 * mbps, 0.30, 0, 0}, // a voz sozinha perde igual
	} {
		t.Run(name, func(t *testing.T) {
			l := newSimLink(t, tc.link, tc.buffer)
			l.loss, l.jitter = tc.loss, tc.jitter
			l.run(5 * time.Second)
			v := l.watch("video", tc.video)
			for second := 0; second < 60; second++ {
				l.run(time.Second)
				l.expect("vídeo que cabe", false)
				v.key = second%20 == 0 // alguém mais assina e pede um keyframe
			}
		})
	}
}

// Uma rota mais longa não é uma fila. Só com voz, o SFU a aprende na hora; durante
// um vídeo não dá para saber, e uma pausa curta basta para aprender.
func TestLongerRouteIsNotCongestion(t *testing.T) {
	l := newSimLink(t, 0, 0)
	l.run(3 * time.Second)
	l.route = 250 * time.Millisecond
	l.run(3 * time.Second)
	v := l.watch("video", 2.5*mbps)
	if got := l.pauses(v, 20*time.Second); len(got) != 0 || v.fwd.paused.Load() {
		t.Fatalf("pausou por uma rota que já era longa: %v", got)
	}
	l.route = 500 * time.Millisecond
	if got := l.pauses(v, 60*time.Second); len(got) != 1 || got[0] > 7*time.Second || v.fwd.paused.Load() {
		t.Fatalf("pausas de %v por uma rota que ficou longa, esperado uma de 5 s", got)
	}
}

// Num link que perde pacotes de qualquer jeito, sem ninguém falar não há voz a
// proteger. Quando alguém fala, uma pausa curta mostra que a perda não é do vídeo.
func TestLossyLinkWithoutVoice(t *testing.T) {
	l := newSimLink(t, 0, 0)
	l.loss, l.voiceOn = 0.30, false
	v := l.watch("video", 2.5*mbps)
	if got := l.pauses(v, 60*time.Second); len(got) != 0 || v.fwd.paused.Load() {
		t.Fatalf("pausas de %v sem voz a proteger", got)
	}
	l.voiceOn = true
	if got := l.pauses(v, 60*time.Second); len(got) != 1 || got[0] > 7*time.Second || v.fwd.paused.Load() {
		t.Fatalf("pausas de %v depois que alguém falou, esperado uma de 5 s", got)
	}
}

// A perda que o link tinha antes não desconta a fila de agora.
func TestPastLossDoesNotHideAQueue(t *testing.T) {
	l := newSimLink(t, 0, 200*time.Millisecond)
	l.loss = 0.30
	l.run(5 * time.Second)
	l.loss, l.bps = 0, 2.2*mbps
	l.watch("video", 2.5*mbps)
	l.run(5 * time.Second)
	l.expect("5 s com a fila cheia", true)
}

// Uma faixa sem a extensão TWCC não gasta números: o buraco pareceria perda. E a
// mesma perda, relatada de novo, conta uma vez.
func TestOnlyRealLossIsCounted(t *testing.T) {
	const id = 3
	d := newDownlink()
	var sent []uint16
	wire := interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
		if ext := h.GetExtension(id); ext != nil {
			sent = append(sent, binary.BigEndian.Uint16(ext))
		}
		return 0, nil
	})
	video := d.BindLocalStream(&interceptor.StreamInfo{
		SSRC: 1, MimeType: webrtc.MimeTypeVP8,
		RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: sdp.TransportCCURI, ID: id}},
	}, wire)
	voice := d.BindLocalStream(&interceptor.StreamInfo{SSRC: 2, MimeType: webrtc.MimeTypeOpus}, wire)
	for seq := uint16(1); seq <= 3; seq++ {
		for _, w := range []interceptor.RTPWriter{video, voice} {
			if _, err := w.Write(&rtp.Header{Version: 2, SequenceNumber: seq}, nil, nil); err != nil {
				t.Fatalf("Write: %v", err)
			}
		}
	}
	if want := []uint16{0, 1, 2}; !slices.Equal(sent, want) {
		t.Fatalf("números TWCC no vídeo: %v, esperado %v", sent, want)
	}

	report := &rtcp.TransportLayerCC{PacketStatusCount: 3, PacketChunks: []rtcp.PacketStatusChunk{
		&rtcp.RunLengthChunk{PacketStatusSymbol: rtcp.TypeTCCPacketNotReceived, RunLength: 3},
	}}
	for _, want := range []int{3, 0} {
		if got := d.readFeedbackLocked(report).lost; got != want {
			t.Fatalf("%d perdas contadas, esperado %d", got, want)
		}
	}
}

// Relógios que se afastam não parecem uma fila crescendo.
func TestClockDriftIsNotCongestion(t *testing.T) {
	d := newDownlink()
	now := d.start
	for i := int64(0); i < 36_000; i++ { // uma hora
		now = now.Add(100 * time.Millisecond)
		transit := 30_000 + i*10 // 100 ppm
		if queue := func() time.Duration {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.queueLocked(transit, true, now)
		}(); queue > 5*time.Millisecond {
			t.Fatalf("fila de %v depois de %v", queue, now.Sub(d.start))
		}
	}
}

// Só para o que não cabe: a tela vem antes das câmeras, e as leves antes das
// pesadas.
func TestCongestionKeepsWhatFits(t *testing.T) {
	for name, tc := range map[string]struct {
		link   float64
		videos []simVideo
		want   []bool
	}{
		"as câmeras cabem":   {1.6 * mbps, []simVideo{{bps: 0.4 * mbps}, {bps: 0.5 * mbps}, {bps: 3 * mbps, key: true}}, []bool{false, false, true}},
		"a tela cabe":        {2.5 * mbps, []simVideo{{bps: 1.4 * mbps}, {bps: 1.5 * mbps}, {bps: 1.6 * mbps, key: true}}, []bool{true, true, false}},
		"a câmera mais leve": {2 * mbps, []simVideo{{bps: 2 * mbps}, {bps: 0.8 * mbps}}, []bool{true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newSimLink(t, tc.link, 300*time.Millisecond)
			l.run(3 * time.Second)
			for _, v := range tc.videos {
				kind := "video"
				if v.key {
					kind = "screen"
				}
				l.watch(kind, v.bps)
			}
			l.run(1500 * time.Millisecond)
			l.expect("depois de congestionar", tc.want...)
			l.run(3 * time.Second)
			l.expect("com a fila vazia", tc.want...)
			l.worstVoice()
			l.run(500 * time.Millisecond)
			if worst := l.worstVoice(); worst > 80*time.Millisecond {
				t.Fatalf("a voz ainda chega %v depois", worst)
			}
		})
	}
}

// pauses registra por quanto tempo cada pausa durou.
func (l *simLink) pauses(v *simVideo, total time.Duration) []time.Duration {
	var out []time.Duration
	var since time.Time
	for end := l.now.Add(total); l.now.Before(end); {
		l.run(100 * time.Millisecond)
		switch paused := v.fwd.paused.Load(); {
		case paused && since.IsZero():
			since = l.now
		case !paused && !since.IsZero():
			out = append(out, l.now.Sub(since).Round(time.Second))
			since = time.Time{}
		}
	}
	return out
}

// Cada tentativa que falha espera mais, até um minuto; quando o link melhora, o
// vídeo volta e fica, e a próxima pausa é curta de novo.
func TestPausedVideoIsRetried(t *testing.T) {
	l := newSimLink(t, 1.5*mbps, 300*time.Millisecond)
	l.run(3 * time.Second)
	v := l.watch("video", 2.5*mbps)
	got := l.pauses(v, 170*time.Second)
	want := []int{5, 10, 20, 40, 60}
	if len(got) != len(want) {
		t.Fatalf("pausas de %v, esperado cerca de %v s", got, want)
	}
	for i := range want {
		if d := got[i] - time.Duration(want[i])*time.Second; d < -time.Second || d > 2*time.Second {
			t.Fatalf("pausas de %v, esperado cerca de %v s", got, want)
		}
	}

	l.bps = 20 * mbps
	l.run(62 * time.Second)
	l.expect("com o link bom", false)
	if again := l.pauses(v, 30*time.Second); len(again) != 0 || v.fwd.paused.Load() {
		t.Fatalf("pausou num link bom: %v", again)
	}
	l.bps = 1.5 * mbps
	if again := l.pauses(v, 8*time.Second); len(again) != 1 || again[0] > 7*time.Second {
		t.Fatalf("a primeira pausa depois de um período bom durou %v, esperado 5 s", again)
	}
}

// Quando uma tentativa dá certo, os outros vídeos não esperam a vez pelo tempo
// das que falharam.
func TestGoodTrialBringsTheOthersBack(t *testing.T) {
	l := newSimLink(t, 1*mbps, 300*time.Millisecond)
	l.run(3 * time.Second)
	screen := l.watch("screen", 2.5*mbps)
	l.watch("video", 2.5*mbps)
	l.pauses(screen, 45*time.Second)
	l.expect("num link ruim", true, true)
	l.bps = 20 * mbps
	for screen.fwd.paused.Load() {
		l.run(time.Second)
	}
	l.run(18 * time.Second)
	l.expect("depois de uma tentativa que deu certo", false, false)
}

// Pausar mais um vídeo antes de qualquer tentativa não conta como uma que falhou.
func TestAnotherPauseIsNotAFailedTrial(t *testing.T) {
	l := newSimLink(t, 2*mbps, 300*time.Millisecond)
	l.run(3 * time.Second)
	l.watch("screen", 3*mbps)
	camera := l.watch("video", 1*mbps)
	l.run(3 * time.Second)
	l.expect("a câmera cabe", true, false)
	l.bps = 0.5 * mbps
	l.run(1500 * time.Millisecond)
	l.expect("o link piorou", true, true)
	l.bps = 20 * mbps
	l.run(6 * time.Second)
	if camera.fwd.paused.Load() && l.videos[0].fwd.paused.Load() {
		t.Fatal("a primeira tentativa não veio 5 s depois da pausa")
	}
}

// Um vídeo que passa muito do que o link leva é tentado menos vezes.
func TestHopelessVideoWaitsLonger(t *testing.T) {
	l := newSimLink(t, 1*mbps, 300*time.Millisecond)
	l.run(3 * time.Second)
	got := l.pauses(l.watch("video", 8*mbps), 80*time.Second)
	if len(got) != 2 || got[0] > 7*time.Second || got[1] < 25*time.Second {
		t.Fatalf("pausas de %v, esperado 5 s e depois mais de 25 s", got)
	}
}

// Uma tela que parou de mudar passa a caber, e volta sem esperar a tentativa.
func TestVideoComesBackWhenItFits(t *testing.T) {
	l := newSimLink(t, 1.5*mbps, 300*time.Millisecond)
	l.run(3 * time.Second)
	v := l.watch("screen", 2.5*mbps)
	l.pauses(v, 9*time.Second) // a segunda pausa, de 10 s
	l.expect("depois da primeira tentativa", true)
	v.setRate(0.3 * mbps)
	l.run(6 * time.Second)
	l.expect("com a tela parada", false)
}

// Os pedidos de retransmissão de um link cheio não o enchem ainda mais, e um
// vídeo pausado não manda nada, nem retransmissões.
func TestResendsAreCapped(t *testing.T) {
	d := newDownlink()
	video := d.streamLocked(7)
	video.video = true
	fwd := &forwarder{kind: "video", fanout: newFanout(nil)}
	d.add(fwd, 7)
	const size = 1000
	resend := func() (accepted int) {
		for i := 0; i < 10_000; i++ {
			if _, ok := d.stamp(video, 5, size, d.start); ok {
				accepted++
			}
		}
		return accepted
	}
	ssn := uint16(5)
	d.stamp(video, ssn, size, d.start)
	if got := resend(); got != resendReserve/size {
		t.Fatalf("%d retransmissões da reserva, esperado %d", got, resendReserve/size)
	}
	for i := 0; i < 200; i++ {
		ssn++
		if _, ok := d.stamp(video, ssn, size, d.start); !ok {
			t.Fatal("um pacote novo foi recusado")
		}
	}
	if got := resend(); got != 200/resendShare {
		t.Fatalf("%d retransmissões para 200 pacotes, esperado %d", got, 200/resendShare)
	}
	voice := d.streamLocked(8)
	for i := 0; i < 1000; i++ {
		if _, ok := d.stamp(voice, 5, size, d.start); !ok {
			t.Fatal("a voz entrou na cota do vídeo")
		}
	}

	video.blocked = true
	ssn++
	if _, ok := d.stamp(video, ssn, size, d.start); ok {
		t.Fatal("um vídeo pausado foi enviado")
	}
	d.remove(fwd)
	if ssn++; video.blocked {
		t.Fatal("o próximo vídeo do slot continua bloqueado")
	}
}

// ---------------------------------------------------------------------------
// Ponta a ponta, com o link emulado no socket de quem assiste.
// ---------------------------------------------------------------------------

type slowConn struct {
	net.PacketConn
	bps   float64
	queue time.Duration
	out   chan slowPacket
}

type slowPacket struct {
	data []byte
	from net.Addr
	at   time.Time
}

func newSlowConn(t *testing.T, bps float64, queue time.Duration) *slowConn {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := &slowConn{PacketConn: conn, bps: bps, queue: queue, out: make(chan slowPacket, 1<<14)}
	go func() {
		defer close(c.out)
		var free time.Time
		for {
			buf := make([]byte, 1600)
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			now := time.Now()
			if free.Before(now) {
				free = now
			}
			if free.Sub(now) > c.queue {
				continue
			}
			free = free.Add(time.Duration(float64(n+28) * 8 / c.bps * float64(time.Second)))
			c.out <- slowPacket{buf[:n], from, free}
		}
	}()
	return c
}

func (c *slowConn) ReadFrom(b []byte) (int, net.Addr, error) {
	pkt, ok := <-c.out
	if !ok {
		return 0, nil, net.ErrClosed
	}
	time.Sleep(time.Until(pkt.at))
	return copy(b, pkt.data), pkt.from, nil
}

// Num link de 1,5 Mbps, uma tela de 3 Mbps é pausada e anunciada, e a voz segue em
// tempo real em vez de esperar atrás dela.
func TestSlowViewerKeepsVoiceInTime(t *testing.T) {
	h := newVoiceTestHarness(t)
	a := h.joinCurrent("user-a")
	a.negotiate()
	waitForConnected(t, a.pc)

	var engine webrtc.SettingEngine
	engine.SetICEUDPMux(webrtc.NewICEUDPMux(nil, newSlowConn(t, 1.5*mbps, 300*time.Millisecond)))
	b := h.joinCurrent("user-b", webrtc.WithSettingEngine(engine))
	var mu sync.Mutex
	var delays []time.Duration
	b.pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			if track.Kind() != webrtc.RTPCodecTypeAudio || len(pkt.Payload) < 9 {
				continue
			}
			sent := time.Unix(0, int64(binary.BigEndian.Uint64(pkt.Payload[1:])))
			mu.Lock()
			delays = append(delays, time.Since(sent))
			mu.Unlock()
		}
	})
	b.negotiate()
	waitForConnected(t, b.pc)
	viewer := h.m.getRoom(h.channel).peer(b.userID)

	stop := make(chan struct{})
	var senders sync.WaitGroup
	t.Cleanup(func() { close(stop); senders.Wait() })
	every := func(interval time.Duration, send func()) {
		senders.Add(1)
		go func() {
			defer senders.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					send()
				}
			}
		}()
	}
	if err := h.m.SetMuted(h.channel, a.userID, a.clientID, false); err != nil {
		t.Fatalf("SetMuted: %v", err)
	}
	micSeq := uint16(0)
	every(20*time.Millisecond, func() {
		micSeq++
		payload := make([]byte, 100)
		payload[0] = micMarker
		binary.BigEndian.PutUint64(payload[1:], uint64(time.Now().UnixNano()))
		_ = a.mic.WriteRTP(&rtp.Packet{
			Header:  rtp.Header{Version: 2, SequenceNumber: micSeq, Timestamp: uint32(micSeq) * 960},
			Payload: payload,
		})
	})

	// Só voz: o link já é medido, pelo feedback que chega nos SSRCs de áudio.
	deadline := time.Now().Add(5 * time.Second)
	for measured := false; !measured; time.Sleep(20 * time.Millisecond) {
		d := viewer.measuredLink()
		d.mu.Lock()
		measured = d.hasFloor
		d.mu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("o feedback TWCC de quem só ouve não é lido")
		}
	}

	kind := republishKinds()[1]
	kind.intent(h, a, true)
	pub := publish(t, a, kind)
	a.negotiate()
	plis := countPLIs(pub)
	seq := uint16(0)
	var still atomic.Bool
	every(3200*time.Microsecond, func() { // 1200 bytes: 3 Mbps
		if still.Load() {
			return
		}
		seq++
		payload := make([]byte, 1200)
		payload[0], payload[1] = keyframeMarker, 1
		if seq%60 == 1 {
			payload[1] = 0
		}
		_ = pub.track.WriteRTP(&rtp.Packet{
			Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 300},
			Payload: payload,
		})
	})
	h.waitAnnounced(kind, a.userID, true)

	if err := h.m.Subscribe(h.channel, b.userID, b.clientID, a.userID, kind.kind); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	paused := func(want bool) func(any) bool {
		return func(event any) bool {
			routes, ok := event.(VoiceVideoRoutes)
			return ok && len(routes.Routes) == 1 && routes.Routes[0].Paused == want
		}
	}
	b.waitEvent("a rota do vídeo", paused(false))
	b.waitEvent("o aviso de vídeo pausado", paused(true))

	time.Sleep(time.Second) // a fila esvazia
	mu.Lock()
	delays = nil
	mu.Unlock()
	before := plis.Load()
	var ssrc uint32
	viewer.mu.Lock()
	for _, s := range viewer.videoSlots {
		if s.owner != nil {
			ssrc = s.ssrc
		}
	}
	viewer.mu.Unlock()
	if err := b.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}}); err != nil {
		t.Fatalf("WriteRTCP: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	got := slices.Clone(delays)
	mu.Unlock()
	if len(got) < 60 {
		t.Fatalf("só %d de 75 pacotes de voz chegaram com o vídeo pausado", len(got))
	}
	if worst := slices.Max(got); worst > 150*time.Millisecond {
		t.Fatalf("a voz chega %v depois com o vídeo pausado", worst)
	}
	if extra := plis.Load() - before; extra != 0 {
		t.Fatalf("%d keyframes pedidos por um vídeo pausado: custam banda a todos os outros", extra)
	}

	// Uma tela que parou de mudar não manda nada: a imagem só volta se o SFU pedir.
	still.Store(true)
	b.waitEvent("a volta do vídeo", paused(false))
	for deadline := time.Now().Add(2 * time.Second); plis.Load() == before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("o vídeo voltou sem um pedido de keyframe")
		}
	}
}
