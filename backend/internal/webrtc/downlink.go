package webrtc

import (
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// O SFU não recodifica vídeo: cada participante recebe a taxa que o publisher
// mandou. Quando ela não cabe no link de alguém, o excesso se acumula na fila
// da rede, e a voz espera atrás dele ou se perde junto. O downlink mede essa
// fila pelo feedback TWCC do participante e pausa os vídeos que não cabem, só
// para ele.
//
// O GCC do pion não serve para decidir isso: a estimativa dele cai para uma
// fração do vídeo num Wi-Fi com jitter que entrega tudo, e para de se atualizar
// num link cheio (guarda só 250 pacotes). O pacer dele também punha voz e vídeo
// na mesma fila, sem limite: a voz chegava mais de 20 s atrasada. Sem pacer, os
// pacotes saem no ritmo em que o publisher, que já faz o seu, os mandou.
const (
	// Um nível de 1 é o que se tolera por tempo indeterminado: 100 ms de fila ou
	// 15% de perda, além do que o link tem sem vídeo. Os dois se somam, e o que
	// passa de 1 vira pontos, por segundo. O limite deixa passar a rajada de um
	// keyframe (uns 200 ms durante 2 s, ou 1 s de perda num buffer curto) e pausa
	// em menos de 1 s o vídeo que não cabe.
	tolerableQueue = 100 * time.Millisecond
	tolerableLoss  = 0.15
	maxQueueLevel  = 8.0
	maxLossLevel   = 3.0
	pauseScore     = 2.5

	// Parte da capacidade medida que os vídeos mantidos podem ocupar. A folga é
	// o que esvazia a fila.
	usableCapacity = 0.8

	// Um vídeo pausado volta quando passa a caber, ou por tentativa: a primeira
	// em 5 s, e o dobro a cada uma que congestiona o link de novo.
	minVideoPause = 5 * time.Second
	maxVideoPause = time.Minute
	trialPeriod   = 15 * time.Second

	// Retransmissões de vídeo que um participante pode receber: um quarto do
	// vídeo enviado, o que cobre 20% de perda, com uma reserva para perdas em
	// rajada. Num link cheio o browser pede de novo tudo o que se perdeu, e
	// atender a todos os pedidos o encheria ainda mais.
	resendShare   = 4
	resendReserve = 100_000 // bytes

	linkMemory  = 500 * time.Millisecond // peso das medidas anteriores
	linkHistory = 4096                   // pacotes à espera do feedback

	voiceLossSample = 100 // pacotes de voz: 2 s de uma pessoa falando

	// rtpOverhead soma os cabeçalhos RTP, SRTP, UDP e IP ao payload.
	rtpOverhead = 60
)

// sentPacket é um pacote enviado cujo feedback ainda não chegou.
type sentPacket struct {
	at      int64 // µs desde downlink.start
	size    int
	seq     uint16
	video   bool
	pending bool
	lost    bool // já contado como perdido; ainda pode chegar
}

// outStream é um SSRC de saída. Guardado por downlink.mu.
type outStream struct {
	video    bool
	numbered bool   // leva a extensão TWCC: só estes entram na medida
	blocked  bool   // vídeo pausado: nem retransmissões saem
	newest   uint16 // maior SSN enviado; o que não passa dele é retransmissão
	started  bool
}

// downlink é o caminho do SFU até um participante. É o último interceptor antes
// do SRTP: numera cada envio (TWCC), inclusive as retransmissões, que com o
// número do pacote original estragariam a medida.
type downlink struct {
	interceptor.NoOp
	start time.Time

	// onChange avisa que algum vídeo foi pausado ou voltou. Chamado sem locks.
	onChange func()

	mu      sync.Mutex // folha: nenhum outro lock é tomado com ele
	nextSeq uint16
	sent    [linkHistory]sentPacket

	streams map[uint32]*outStream     // por SSRC
	videos  map[*forwarder]*outStream // os que ocupam um slot agora

	resendCredit int // bytes que ainda podem ser retransmitidos

	// floor é o menor trânsito visto (µs, com a diferença entre os relógios
	// embutida): a fila é o que passa dele. Sem vídeo, é refeito a cada segundo,
	// e assim o atraso que não vem do vídeo entra nele.
	floor, nextFloor int64
	floorAt          time.Time
	hasFloor         bool
	lastVideoAt      time.Time
	lastVoiceAt      time.Time

	// lossFloor é a perda sem vídeo, medida nos últimos pacotes de voz.
	lossFloor             float64
	hasLossFloor          bool
	voiceLost, voiceTotal float64

	// Somas com esquecimento exponencial (linkMemory).
	lastReportAt      time.Time
	lost, total       float64
	videoBytes, spanS float64

	score       float64
	settleUntil time.Time

	// capacity é a taxa de vídeo que chegava durante o último
	// congestionamento, em bytes/s.
	capacity  float64
	pausedAt  time.Time
	resumedAt time.Time
	pause     time.Duration // espera até a próxima tentativa; 0 = o mínimo
}

// downlinks cria um downlink por PeerConnection e o entrega ao peer dono dela.
type downlinks struct {
	byPC sync.Map // PeerConnection.ID() → *downlink
}

func (l *downlinks) NewInterceptor(id string) (interceptor.Interceptor, error) {
	d := newDownlink()
	l.byPC.Store(id, d)
	return d, nil
}

func (l *downlinks) take(id string) *downlink {
	d, ok := l.byPC.LoadAndDelete(id)
	if !ok {
		return nil
	}
	return d.(*downlink)
}

func newDownlink() *downlink {
	return &downlink{
		start:        time.Now(),
		streams:      make(map[uint32]*outStream),
		videos:       make(map[*forwarder]*outStream),
		resendCredit: resendReserve,
	}
}

// streamLocked devolve o estado de um SSRC de saída. O caller segura d.mu.
func (d *downlink) streamLocked(ssrc uint32) *outStream {
	s := d.streams[ssrc]
	if s == nil {
		s = &outStream{}
		d.streams[ssrc] = s
	}
	return s
}

func (d *downlink) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var extID uint8
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == sdp.TransportCCURI {
			extID = uint8(e.ID)
		}
	}
	d.mu.Lock()
	stream := d.streamLocked(info.SSRC)
	stream.video = strings.HasPrefix(info.MimeType, "video")
	stream.numbered = extID != 0
	d.mu.Unlock()

	return interceptor.RTPWriterFunc(func(
		header *rtp.Header, payload []byte, attrs interceptor.Attributes,
	) (int, error) {
		seq, ok := d.stamp(stream, header.SequenceNumber, len(payload)+rtpOverhead, time.Now())
		if !ok {
			return len(payload), nil
		}
		if stream.numbered {
			// O header pode ser de um pacote guardado para retransmissão, ou ter
			// extensões divididas com os outros ouvintes: a original não muda.
			numbered := *header
			numbered.Extensions = append(make([]rtp.Extension, 0, len(header.Extensions)+1), header.Extensions...)
			if err := numbered.SetExtension(extID, []byte{byte(seq >> 8), byte(seq)}); err != nil {
				return 0, err
			}
			header = &numbered
		}
		return writer.Write(header, payload, attrs)
	})
}

// stamp registra um envio e devolve o número TWCC dele. Falso: o pacote não deve
// sair, porque o vídeo está pausado ou as retransmissões passaram da cota.
func (d *downlink) stamp(stream *outStream, ssn uint16, size int, now time.Time) (uint16, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if stream.video {
		if stream.blocked {
			return 0, false
		}
		if stream.started && !seqNewer(ssn, stream.newest) {
			if d.resendCredit < size {
				return 0, false
			}
			d.resendCredit -= size
		} else {
			stream.newest, stream.started = ssn, true
			d.resendCredit = min(d.resendCredit+size/resendShare, resendReserve)
		}
		d.lastVideoAt = now
	} else {
		d.lastVoiceAt = now
	}
	if !stream.numbered {
		return 0, true // um número que o pacote não leva pareceria uma perda
	}
	seq := d.nextSeq
	d.nextSeq++
	d.sent[seq%linkHistory] = sentPacket{
		at: now.Sub(d.start).Microseconds(), size: size, seq: seq, video: stream.video, pending: true,
	}
	return seq, true
}

func (d *downlink) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(
		b []byte, attrs interceptor.Attributes,
	) (int, interceptor.Attributes, error) {
		n, attrs, err := reader.Read(b, attrs)
		if err != nil {
			return n, attrs, err
		}
		if attrs == nil {
			attrs = make(interceptor.Attributes)
		}
		packets, err := attrs.GetRTCPPackets(b[:n])
		if err != nil {
			return n, attrs, err
		}
		for _, packet := range packets {
			if feedback, ok := packet.(*rtcp.TransportLayerCC); ok && d.onFeedback(feedback, time.Now()) {
				d.changed()
			}
		}
		return n, attrs, nil
	})
}

func (d *downlink) changed() {
	d.mu.Lock()
	onChange := d.onChange
	d.mu.Unlock()
	if onChange != nil {
		onChange()
	}
}

// linkReport resume um feedback TWCC.
type linkReport struct {
	received, lost int
	videoBytes     int
	transit        int64 // o menor trânsito, em µs
}

// readFeedbackLocked casa um feedback com os envios. O caller segura d.mu.
func (d *downlink) readFeedbackLocked(feedback *rtcp.TransportLayerCC) linkReport {
	report := linkReport{transit: math.MaxInt64}
	seq := feedback.BaseSequenceNumber
	left := int(feedback.PacketStatusCount)
	arrival := int64(feedback.ReferenceTime) * 64_000 // unidades de 64 ms
	deltas := feedback.RecvDeltas

	status := func(symbol uint16) {
		if left == 0 {
			return // preenchimento do último chunk
		}
		left--
		p := &d.sent[seq%linkHistory]
		known := p.pending && p.seq == seq
		seq++

		if symbol == rtcp.TypeTCCPacketNotReceived {
			if known && !p.lost {
				p.lost = true
				report.lost++
			}
			return
		}
		if len(deltas) == 0 {
			return
		}
		arrival += deltas[0].Delta
		deltas = deltas[1:]
		if !known {
			return
		}
		p.pending = false
		report.received++
		report.transit = min(report.transit, arrival-p.at)
		if p.video {
			report.videoBytes += p.size
		}
	}
	for _, chunk := range feedback.PacketChunks {
		switch chunk := chunk.(type) {
		case *rtcp.RunLengthChunk:
			for i := uint16(0); i < chunk.RunLength; i++ {
				status(chunk.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			for _, symbol := range chunk.SymbolList {
				status(symbol)
			}
		}
	}
	return report
}

// queueLocked devolve quanto o pacote mais rápido do feedback esperou além do
// normal. O menor de vários ignora o jitter: só uma fila que não esvazia atrasa
// todos. O caller segura d.mu.
func (d *downlink) queueLocked(transit int64, videoFlows bool, now time.Time) time.Duration {
	switch {
	case !d.hasFloor:
		d.hasFloor = true
		d.floor, d.nextFloor, d.floorAt = transit, transit, now
	case videoFlows:
		// Os relógios se afastam até uns 0,2 ms por segundo.
		if elapsed := now.Sub(d.floorAt); elapsed >= time.Second {
			d.floor += elapsed.Microseconds() / 5000
			d.floorAt = now
		}
		d.nextFloor = transit
	default:
		d.nextFloor = min(d.nextFloor, transit)
		if now.Sub(d.floorAt) >= time.Second {
			d.floor, d.nextFloor, d.floorAt = d.nextFloor, transit, now
		}
	}
	d.floor = min(d.floor, transit)
	return time.Duration(transit-d.floor) * time.Microsecond
}

// onFeedback mede o link e pausa os vídeos que não cabem nele. Diz se pausou
// algum.
func (d *downlink) onFeedback(feedback *rtcp.TransportLayerCC, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	report := d.readFeedbackLocked(feedback)
	if report.received+report.lost == 0 {
		return false
	}
	videoFlows := now.Sub(d.lastVideoAt) < time.Second

	elapsed := now.Sub(d.lastReportAt)
	d.lastReportAt = now
	keep := math.Exp(-elapsed.Seconds() / linkMemory.Seconds())
	elapsed = min(elapsed, linkMemory)
	d.lost = d.lost*keep + float64(report.lost)
	d.total = d.total*keep + float64(report.received+report.lost)
	d.videoBytes = d.videoBytes*keep + float64(report.videoBytes)
	d.spanS = d.spanS*keep + elapsed.Seconds()

	var queueLevel float64
	if report.received > 0 {
		queue := d.queueLocked(report.transit, videoFlows, now)
		queueLevel = min(float64(queue)/float64(tolerableQueue), maxQueueLevel)
	}
	if !videoFlows || now.Before(d.settleUntil) {
		if !videoFlows {
			d.noteVoiceLossLocked(report)
		}
		// Nada disto é do vídeo que passa agora.
		d.score, d.lost, d.total, d.videoBytes, d.spanS = 0, 0, 0, 0, 0
		return false
	}
	level := queueLevel
	// Sem saber quanto o link perde de qualquer jeito, a perda só conta se há voz
	// para proteger, e a pausa serve para medi-lo.
	if d.hasLossFloor || now.Sub(d.lastVoiceAt) < time.Second {
		loss := d.lost / d.total
		d.lossFloor -= max(0, d.lossFloor-loss) / 50 // o link melhorou: em uns 5 s
		level += min(max(0, loss-d.lossFloor)/tolerableLoss, maxLossLevel)
	}
	// Um intervalo sem feedback não vale por congestionamento.
	counted := min(elapsed, linkMemory/2).Seconds()
	d.score = max(0, d.score+(level-1)*counted)
	if d.score < pauseScore || d.spanS == 0 {
		return false
	}
	return d.pauseExcessLocked(queueLevel, now)
}

// noteVoiceLossLocked mede a perda enquanto só passa voz: num link que perde
// pacotes de qualquer jeito, pausar o vídeo não ajuda a voz. O caller segura
// d.mu.
func (d *downlink) noteVoiceLossLocked(report linkReport) {
	d.voiceLost += float64(report.lost)
	d.voiceTotal += float64(report.received + report.lost)
	if d.voiceTotal < voiceLossSample {
		return
	}
	d.lossFloor, d.hasLossFloor = d.voiceLost/d.voiceTotal, true
	d.voiceLost, d.voiceTotal = d.voiceLost/2, d.voiceTotal/2
}

// pauseExcessLocked mantém os vídeos que cabem no que o link vinha entregando e
// pausa os outros, sempre pelo menos um. O caller segura d.mu.
func (d *downlink) pauseExcessLocked(queueLevel float64, now time.Time) bool {
	active := d.videosLocked(false)
	if len(active) == 0 {
		return false
	}
	d.capacity = d.videoBytes / d.spanS
	d.score = 0

	used, wanted, excess := 0.0, 0.0, active[:0:0]
	for _, f := range active {
		rate := f.fanout.bytesPerSecond()
		if !math.IsInf(rate, 1) {
			wanted += rate
		}
		if used+rate <= usableCapacity*d.capacity {
			used += rate
		} else {
			excess = append(excess, f)
		}
	}
	if len(excess) == 0 {
		excess = active[len(active)-1:]
		used -= excess[0].fanout.bytesPerSecond()
	}
	for _, f := range excess {
		f.paused.Store(true)
		d.videos[f].blocked = true
	}

	// A primeira pausa é curta: pode ter sido só um soluço da rede. Uma
	// tentativa que falhou espera o dobro, ou mais se o vídeo passa muito do
	// que o link leva.
	if d.pause == 0 {
		d.pause = minVideoPause
	} else if d.resumedAt.After(d.pausedAt) {
		over := min(wanted/max(d.capacity, 1), float64(maxVideoPause/minVideoPause))
		d.pause = min(max(2*d.pause, time.Duration(over*float64(minVideoPause))), maxVideoPause)
	}
	d.pausedAt = now

	// O que já está na fila ainda vai chegar atrasado: ela só esvazia com a
	// folga que os vídeos mantidos deixam.
	free := 1 - min(used/max(d.capacity, 1), usableCapacity)
	drain := time.Duration(queueLevel * float64(tolerableQueue) / free)
	d.settleUntil = now.Add(drain + linkMemory)
	return true
}

// tick, chamado a cada segundo, retoma no máximo um vídeo pausado: um que passou
// a caber ou, se não há nenhum e a espera venceu, o de maior prioridade. Um de
// cada vez, para saber qual congestiona o link.
func (d *downlink) tick(now time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.resumedAt.After(d.pausedAt) && now.Sub(d.resumedAt) > trialPeriod {
		d.pause = 0 // a última tentativa deu certo
	}
	var resumed *forwarder
	waited := min(now.Sub(d.pausedAt), now.Sub(d.resumedAt))
	if paused := d.videosLocked(true); len(paused) > 0 && waited >= minVideoPause {
		used := 0.0
		for _, f := range d.videosLocked(false) {
			used += f.fanout.bytesPerSecond()
		}
		fits := slices.IndexFunc(paused, func(f *forwarder) bool {
			return used+f.fanout.bytesPerSecond() <= usableCapacity*d.capacity
		})
		if fits >= 0 {
			resumed = paused[fits]
		} else if waited >= d.pause {
			resumed = paused[0]
		}
	}
	if resumed != nil {
		d.resumedAt = now
		d.score = 0
		d.videos[resumed].blocked = false
		resumed.paused.Store(false)
	}
	d.mu.Unlock()

	if resumed != nil {
		d.changed()
		// Uma tela parada não manda nada até alguém pedir um keyframe.
		resumed.owner.requestKeyframe(resumed.fanout.track)
	}
}

// videosLocked lista os vídeos pausados ou os ativos, por prioridade: telas
// antes de câmeras e, entre iguais, o mais leve primeiro. O caller segura d.mu.
func (d *downlink) videosLocked(paused bool) []*forwarder {
	var out []*forwarder
	for f := range d.videos {
		if f.paused.Load() == paused {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b *forwarder) int {
		if a.kind != b.kind {
			if a.kind == "screen" {
				return -1
			}
			return 1
		}
		if ra, rb := a.fanout.bytesPerSecond(), b.fanout.bytesPerSecond(); ra != rb {
			if ra < rb {
				return -1
			}
			return 1
		}
		return int(a.routeID) - int(b.routeID)
	})
	return out
}

// add passa a contar um forwarder de vídeo, que começa ativo.
func (d *downlink) add(f *forwarder, ssrc uint32) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	stream := d.streamLocked(ssrc)
	stream.blocked = false
	d.videos[f] = stream
}

func (d *downlink) remove(f *forwarder) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if stream := d.videos[f]; stream != nil {
		stream.blocked = false
		delete(d.videos, f)
	}
}

// attachDownlink liga ao peer o downlink criado com a PeerConnection dele.
func (p *Peer) attachDownlink(pc *webrtc.PeerConnection) *downlink {
	d := p.m.api.downlinks.take(pc.ID())
	if d != nil {
		d.mu.Lock()
		d.onChange = p.syncPausedVideos
		d.mu.Unlock()
	}
	return d
}

func (p *Peer) measuredLink() *downlink {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.link
}

// syncPausedVideos leva para as rotas de vídeo o que o downlink pausou ou
// retomou. Lê o estado atual em vez de recebê-lo: duas mudanças seguidas podem
// chegar aqui fora de ordem.
func (p *Peer) syncPausedVideos() {
	p.mu.Lock()
	before := p.slotRoutesLocked(routeScopeVideo)
	for _, s := range p.videoSlots {
		if s != nil {
			s.paused = s.fwd != nil && s.fwd.paused.Load()
		}
	}
	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)
}
