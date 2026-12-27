package webrtc

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

var errVideoRouteIDsExhausted = errors.New("IDs de atribuição de vídeo esgotados")

// Buffers curtos absorvem jitter de scheduler sem transformar congestionamento
// em centenas de ms de latência. Vídeo recebe mais espaço porque um frame pode
// ocupar dezenas de pacotes RTP em 1080p/30.
const (
	audioForwarderBuffer = 64
	videoForwarderBuffer = 128
)

// slot é um slot de envio pré-alocado de um subscriber (D5): uma
// TrackLocalStaticRTP fixa, bound a um RTPSender na renegociação de join.
// Trocar o ocupante (publisher) = iniciar/parar o forwarder — SEM
// renegociação de SDP (o SSRC do slot é estável; o SSN é traduzido por slot).
type slot struct {
	peer   *Peer
	sender *webrtc.RTPSender
	local  *webrtc.TrackLocalStaticRTP
	ssrc   uint32 // SSRC fixo do sender (evita colisão de CSRC na sessão BUNDLE)

	// ocupação — guardados por peer.mu
	owner *Peer
	kind  string // "video" | "screen" | "audio" | "screen_audio"
	src   *webrtc.TrackRemote
	fwd   *forwarder
	// paused é o que as rotas já anunciaram; quem decide é o downlink.
	paused bool

	translator ssnTranslator
}

// assignWithFanout faz o slot forwardar a track do publisher via o fanout
// dela (o caller segura o peer.mu do SUBSCRIBER; o fanout já foi resolvido no
// publisher sem segurar este lock — ver Peer.fanoutFor). Se já havia
// forwarder, ele é terminado (o slot muda de ocupante/track).
func (s *slot) assignWithFanout(
	owner *Peer,
	kind string,
	track *webrtc.TrackRemote,
	fanout *fanout,
) {
	if s.fwd != nil {
		s.fwd.finish()
		s.fwd = nil
	}

	s.owner = owner
	s.kind = kind
	s.src = track
	s.paused = false
	s.fwd = newForwarder(s, owner, kind, fanout)
	if isVideoKind(kind) {
		s.fwd.link.add(s.fwd, s.ssrc)
	}

	// Só o novo forwarder traduz pacotes daqui em diante. Um pacote do antigo
	// que já foi traduzido ainda pode sair, mas leva o CSRC da época anterior.
	s.translator.begin(s.fwd)

	fanout.subscribe(s.fwd)
	s.fwd.start()
}

// release para de forwardar (slot fica vazio — sem pacotes, D5). O
// translator preserva o lastSSN para o próximo ocupante continuar o SSN de
// forma monótona (o caller segura peer.mu).
func (s *slot) release() {
	s.owner = nil
	s.paused = false
	if s.fwd != nil {
		s.translator.end(s.fwd)
		s.fwd.finish()
		s.fwd = nil
	}
}

// startRTCPFeedback consome feedback RTCP do receiver deste slot. Vale também
// para os de áudio: o feedback TWCC, que mede o link inteiro, chega pelo SSRC de
// qualquer um deles e só passa pelos interceptors se alguém o ler. Como o SFU
// reescreve o stream para uma TrackLocal própria, PLI/NACK recebidos aqui não
// chegam automaticamente ao publisher. Para vídeo/screen, convertemos feedback
// de perda em PLI para a track de origem atual, permitindo recuperação de
// keyframe em vez de deixar o subscriber preto/congelado.
func (s *slot) startRTCPFeedback() {
	if s == nil || s.sender == nil || s.peer == nil {
		return
	}

	go func() {
		for {
			packets, _, err := s.sender.ReadRTCP()
			if err != nil {
				return
			}

			needsKeyframe := false
			for _, packet := range packets {
				switch packet.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					needsKeyframe = true
				case *rtcp.TransportLayerNack:
					// RegisterDefaultInterceptors já instala o NACK responder
					// no stream de saída e retransmite do cache usando o SSN do
					// slot. Transformar todo NACK em PLI criava keyframe storms.
				}
			}
			if !needsKeyframe {
				continue
			}

			s.peer.mu.Lock()
			owner := s.owner
			fwd := s.fwd
			s.peer.mu.Unlock()

			// Num vídeo pausado, o keyframe só custaria banda aos outros.
			if owner == nil || fwd == nil || !isVideoKind(fwd.kind) || fwd.paused.Load() {
				continue
			}

			owner.requestKeyframe(fwd.fanout)
		}
	}()
}

// forwarder é a goroutine de UM subscriber (slot): recebe os pacotes do
// fanout da track do publisher, traduz o SSN por slot e escreve na track local
// do slot. Uma por par (publisher → slot) ativo. NUNCA chama ReadRTP na track
// do publisher — isso é feito uma única vez pelo fanout (ver fanout).
type forwarder struct {
	slot   *slot
	owner  *Peer
	kind   string
	fanout *fanout

	// paused para o vídeo que não cabe no link do participante (downlink.go).
	link   *downlink
	paused atomic.Bool

	// Identificador de época de atribuição (RFC 3550 CSRC, CC=1). Imutável
	// durante a vida do forwarder para que escritas atrasadas retenham o CSRC
	// antigo e nunca aloquem no hot path de escrita.
	routeID   uint32
	routeCSRC []uint32

	ch   chan *rtp.Packet
	done chan struct{}
	once sync.Once

	wasMuted          bool
	waitingKeyframe   atomic.Bool
	newestSeq         uint16 // pacote de vídeo mais novo que já passou por aqui
	hasNewestSeq      bool
	lastKeyframePLIAt time.Time
	resyncNeeded      atomic.Bool
}

func newForwarder(
	slot *slot,
	owner *Peer,
	kind string,
	fanout *fanout,
) *forwarder {
	bufferSize := audioForwarderBuffer
	var routeID uint32
	var routeCSRC []uint32
	var link *downlink
	if slot != nil && slot.peer != nil {
		link = slot.peer.link
	}
	if isVideoKind(kind) {
		bufferSize = videoForwarderBuffer
		if slot != nil && slot.peer != nil {
			routeID = slot.peer.nextVideoRouteCSRCLocked()
			if routeID != 0 {
				routeCSRC = []uint32{routeID}
			}
		}
	}

	f := &forwarder{
		routeID:   routeID,
		routeCSRC: routeCSRC,
		slot:      slot,
		owner:     owner,
		kind:      kind,
		fanout:    fanout,
		link:      link,
		ch:        make(chan *rtp.Packet, bufferSize),
		done:      make(chan struct{}),
		// Quem ocupa o slot já pede o primeiro keyframe (sendPLIBurst).
		lastKeyframePLIAt: time.Now(),
	}
	f.waitingKeyframe.Store(isVideoKind(kind))
	return f
}

// writeRTP carimba o CSRC traduzido da época de atribuição nos pacotes de
// vídeo (RFC 3550 / RFC 7667 §3.6.2) e descarta extensões herdadas do
// publisher para evitar colisão de extmap entre PeerConnections. A marca
// pertence ao forwarder, então escritas atrasadas mantêm o CSRC antigo.
func (f *forwarder) writeRTP(pkt *rtp.Packet) error {
	if isVideoKind(f.kind) {
		if f.routeID == 0 {
			return errVideoRouteIDsExhausted
		}
		pkt.Extensions = nil
		pkt.Extension = false
		pkt.CSRC = f.routeCSRC
	}
	return f.slot.local.WriteRTP(pkt)
}

func (f *forwarder) start() { go f.run() }

// finish encerra o forwarder e o remove do fanout (idempotente). Chamado quando
// o slot muda de ocupante, é liberado, ou quando o fanout é destruído.
func (f *forwarder) finish() {
	f.once.Do(func() {
		close(f.done)
		f.fanout.unsubscribe(f)
		f.link.remove(f)
	})
}

// run consome os pacotes do fanout, traduz o SSN e escreve no slot. Termina
// quando encerrado (done) ou quando o WriteRTP falha (PC fechada).
func (f *forwarder) run() {
	defer f.finish()

	for {
		select {
		case <-f.done:
			return

		case pkt, ok := <-f.ch:
			if !ok {
				return
			}

			if f.resyncNeeded.Swap(false) && isVideoKind(f.kind) {
				// Houve overflow local antes do envio. Como o translator esconde
				// o gap de SSN, continuar o frame produziria corrupção visual no
				// decoder. Descartamos até um novo keyframe.
				f.waitingKeyframe.Store(true)
				f.slot.translator.restart(f)
				f.lastKeyframePLIAt = time.Time{}
			}

			// Um início de keyframe retransmitido não serve a quem espera um: o
			// resto daquele frame já foi descartado.
			late := isVideoKind(f.kind) && f.isLate(pkt.SequenceNumber)

			if f.paused.Load() {
				// Ao voltar, o downlink pede o keyframe; daqui, só se ele demorar.
				f.waitingKeyframe.Store(true)
				f.lastKeyframePLIAt = time.Now()
				continue
			}

			// O mute vale só para o microfone. O áudio da tela ("screen_audio")
			// tem faixa própria e segue sendo encaminhado com o mic mutado.
			if f.kind == "audio" {
				if f.owner.isMuted() {
					f.wasMuted = true
					continue
				}

				if f.wasMuted {
					// O SSN da fonte avançou enquanto os pacotes eram
					// descartados. Recalcula o offset para continuar
					// exatamente após o último SSN enviado pelo slot.
					f.slot.translator.restart(f)
					f.wasMuted = false
				}
			} else if f.waitingKeyframe.Load() {
				if late || !isVideoKeyframe(f.fanout.track, pkt) {
					now := time.Now()
					if f.lastKeyframePLIAt.IsZero() || now.Sub(f.lastKeyframePLIAt) >= 500*time.Millisecond {
						f.lastKeyframePLIAt = now
						f.owner.requestKeyframe(f.fanout)
					}
					continue
				}

				// O primeiro pacote encaminhado para este subscriber deve iniciar
				// um frame decodificável. Isso evita tela cinza quando ele entra
				// no meio de um GOP ou perde o keyframe inicial.
				f.waitingKeyframe.Store(false)
				f.slot.translator.restart(f)
			}

			switch f.slot.translator.forward(pkt, f) {
			case forwardSkip:
				continue
			case forwardStop:
				return
			}

			if err := f.writeRTP(pkt); err != nil {
				return
			}
		}
	}
}

// isLate diz se um pacote mais novo que seq já passou por este forwarder. Só
// olha até onde o SRTP ainda aceita um pacote atrasado: mais longe que isso, a
// numeração do publisher é que mudou.
func (f *forwarder) isLate(seq uint16) bool {
	if f.hasNewestSeq && f.newestSeq-seq < srtpReplayWindow {
		return true
	}
	f.newestSeq, f.hasNewestSeq = seq, true
	return false
}

// fanout é o ÚNICO reader de uma TrackRemote do publisher: lê cada pacote uma
// única vez e distribui cópias para os forwarders ativos (1 por subscriber).
//
// Sem o fanout, cada subscriber criava um forwarder chamando ReadRTP() na mesma
// track — e como ReadRTP consome o pacote, 2+ subscribers COMPETIAM pelos
// pacotes (cada um recebia uma fração do stream, com perdas aleatórias). O
// fanout centraliza a leitura e replica para N subscribers.
type fanout struct {
	track *webrtc.TrackRemote

	mu        sync.RWMutex
	subs      map[*forwarder]struct{}
	done      chan struct{}
	startOnce sync.Once
	closeOnce sync.Once

	// Confirmação de uma republicação (ver Peer.armRepublish): o sequence
	// number mais novo que o reader já leu (-1 antes do primeiro) e o pedido
	// armado, se houver.
	newestSeq atomic.Int32
	republish atomic.Pointer[republishConfirmation]

	// Pedidos de keyframe (ver requestKeyframe).
	keyframeMu      sync.Mutex
	keyframeAskedAt time.Time
	keyframeQueued  bool

	// Taxa da track. A janela em andamento é só do reader.
	rate        atomic.Uint64 // float64, em bytes/s
	windowBytes int
	windowStart time.Time
}

func newFanout(track *webrtc.TrackRemote) *fanout {
	f := &fanout{
		track: track,
		subs:  make(map[*forwarder]struct{}),
		done:  make(chan struct{}),
	}
	f.newestSeq.Store(-1)
	return f
}

// start inicia o reader único da track uma única vez (ver Peer.fanoutFor).
func (f *fanout) start() {
	f.startOnce.Do(func() {
		go f.readLoop()
	})
}

// subscribe adiciona um forwarder (chamado com o fanout.mu solto — adquire
// internamente).
func (f *fanout) subscribe(fwd *forwarder) {
	f.mu.Lock()
	select {
	case <-f.done:
		f.mu.Unlock()
		return
	default:
	}
	f.subs[fwd] = struct{}{}
	f.mu.Unlock()
}

// unsubscribe remove um forwarder (idempotente).
func (f *fanout) unsubscribe(fwd *forwarder) {
	f.mu.Lock()
	delete(f.subs, fwd)
	f.mu.Unlock()
}

// destroy encerra o reader e todos os forwarders (idempotente). Chamado quando
// a track é substituída (renegociação) ou o publisher sai/fecha.
func (f *fanout) destroy() {
	f.closeOnce.Do(func() {
		close(f.done)
		f.mu.Lock()
		subs := make([]*forwarder, 0, len(f.subs))
		for s := range f.subs {
			subs = append(subs, s)
		}
		f.subs = make(map[*forwarder]struct{})
		f.mu.Unlock()
		for _, s := range subs {
			s.finish()
		}
	})
}

// readLoop é o reader único da track: lê cada pacote uma vez e distribui aos
// forwarders. Termina quando a track encerra (publisher saiu, PC fechou ou
// receiver resetado na renegociação).
func (f *fanout) readLoop() {
	defer f.destroy()
	for {
		select {
		case <-f.done:
			return
		default:
		}
		pkt, _, err := f.track.ReadRTP()
		if err != nil {
			return
		}
		f.noteRead(pkt.SequenceNumber)
		f.measure(len(pkt.Payload)+rtpOverhead, time.Now())
		f.distribute(pkt)
	}
}

// needsKeyframe diz se algum participante ainda espera um keyframe da track.
func (f *fanout) needsKeyframe() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	for s := range f.subs {
		if s.waitingKeyframe.Load() && !s.paused.Load() {
			return true
		}
	}
	return false
}

// keyframeSpacing é o menor intervalo entre dois pedidos de keyframe da mesma
// track. O encoder do Chromium também não faz dois em menos tempo que isso.
const keyframeSpacing = 300 * time.Millisecond

// requestKeyframe pede um keyframe ao publisher. Todos os espectadores pedem para
// a mesma track, e cada keyframe vai inteiro para todos: os pedidos seguidos viram
// um só, no fim do intervalo. Ele não pode ser descartado, porque quem pediu pode
// ter perdido justamente o keyframe que acabou de sair.
func (f *fanout) requestKeyframe(pc *webrtc.PeerConnection) {
	if f == nil || f.track == nil || pc == nil {
		return
	}
	f.keyframeMu.Lock()
	defer f.keyframeMu.Unlock()
	if f.keyframeQueued {
		return
	}
	wait := keyframeSpacing - time.Since(f.keyframeAskedAt)
	if wait <= 0 {
		f.sendPLILocked(pc)
		return
	}
	f.keyframeQueued = true
	time.AfterFunc(wait, func() {
		f.keyframeMu.Lock()
		defer f.keyframeMu.Unlock()
		f.keyframeQueued = false
		select {
		case <-f.done:
		default:
			f.sendPLILocked(pc)
		}
	})
}

// sendPLILocked manda o pedido (D7), para o SSRC da track. O caller segura
// f.keyframeMu.
func (f *fanout) sendPLILocked(pc *webrtc.PeerConnection) {
	f.keyframeAskedAt = time.Now()
	_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(f.track.SSRC())}})
}

// measure atualiza a taxa da track a cada segundo. A média com as anteriores
// amortece os keyframes que cada novo espectador provoca.
func (f *fanout) measure(size int, now time.Time) {
	if f.windowStart.IsZero() {
		f.windowStart = now
	}
	if elapsed := now.Sub(f.windowStart); elapsed >= time.Second {
		rate := float64(f.windowBytes) / elapsed.Seconds()
		if previous := math.Float64frombits(f.rate.Load()); previous > 0 {
			rate = (rate + 3*previous) / 4
		}
		f.rate.Store(math.Float64bits(rate))
		f.windowStart, f.windowBytes = now, 0
	}
	f.windowBytes += size
}

// bytesPerSecond é a taxa da track, com os cabeçalhos. Infinita enquanto não
// foi medida: um vídeo desconhecido não cabe em lugar nenhum.
func (f *fanout) bytesPerSecond() float64 {
	if rate := math.Float64frombits(f.rate.Load()); rate > 0 {
		return rate
	}
	return math.Inf(1)
}

// distribute replica o pacote aos forwarders ativos sem alocar uma slice de
// subscribers a cada pacote. Em overflow descartamos o pacote MAIS ANTIGO e
// mantemos o mais novo, evitando aumentar a latência. Para vídeo/screen,
// qualquer overflow também força resync por keyframe para nunca entregar ao
// decoder um frame parcialmente perdido.
func (f *fanout) distribute(pkt *rtp.Packet) {
	f.mu.RLock()
	defer f.mu.RUnlock()

	subCount := len(f.subs)

	for s := range f.subs {
		p := pkt
		if subCount > 1 {
			p = cloneRTPPacket(pkt)
		}

		select {
		case s.ch <- p:
			continue
		default:
		}

		// Mantém a fila próxima do tempo real: remove o mais antigo.
		select {
		case <-s.ch:
		default:
		}

		if isVideoKind(s.kind) {
			s.resyncNeeded.Store(true)
		}

		// Best effort: o consumidor pode ter alterado a fila entre os selects.
		select {
		case s.ch <- p:
		default:
		}
	}
}

// cloneRTPPacket precisa copiar apenas a struct/header, porque cada forwarder
// altera SequenceNumber. O payload é imutável neste SFU e TrackLocalStaticRTP
// copia a struct antes de ajustar SSRC/PT, portanto compartilhar []byte evita
// uma alocação grande por pacote por subscriber. As extensões também são
// divididas: quem grava nelas (downlink) copia antes.
func cloneRTPPacket(pkt *rtp.Packet) *rtp.Packet {
	c := *pkt
	return &c
}

func isVideoKeyframe(track *webrtc.TrackRemote, pkt *rtp.Packet) bool {
	if track == nil || pkt == nil || len(pkt.Payload) == 0 {
		return false
	}

	switch strings.ToLower(track.Codec().MimeType) {
	case strings.ToLower(webrtc.MimeTypeVP8):
		var p codecs.VP8Packet
		payload, err := p.Unmarshal(pkt.Payload)
		if err != nil || p.S != 1 || p.PID != 0 || len(payload) == 0 {
			return false
		}
		// RFC 6386: bit 0 do primeiro byte do frame tag é 0 em keyframe.
		return payload[0]&0x01 == 0

	case strings.ToLower(webrtc.MimeTypeVP9):
		var p codecs.VP9Packet
		if _, err := p.Unmarshal(pkt.Payload); err != nil {
			return false
		}
		return p.B && !p.P

	case strings.ToLower(webrtc.MimeTypeH264):
		return isH264RandomAccessPacket(pkt.Payload)

	default:
		// Codec desconhecido: não bloqueie indefinidamente um stream válido.
		return true
	}
}

func isH264RandomAccessPacket(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}

	const (
		naluTypeMask = 0x1f
		idrType      = 5
		spsType      = 7
		ppsType      = 8
		stapAType    = 24
		fuAType      = 28
	)

	switch typ := payload[0] & naluTypeMask; typ {
	case idrType, spsType, ppsType:
		return true

	case fuAType:
		if len(payload) < 2 {
			return false
		}
		start := payload[1]&0x80 != 0
		originalType := payload[1] & naluTypeMask
		return start && originalType == idrType

	case stapAType:
		for off := 1; off+2 <= len(payload); {
			n := int(binary.BigEndian.Uint16(payload[off : off+2]))
			off += 2
			if n <= 0 || off+n > len(payload) {
				return false
			}
			typ := payload[off] & naluTypeMask
			if typ == idrType || typ == spsType || typ == ppsType {
				return true
			}
			off += n
		}
	}

	return false
}

// ssnTranslator traduz o sequence number por slot (prática padrão de SFU):
// o SSN do publisher é remapeado para continuar a sequência do slot, de modo
// que o subscriber veja um stream contínuo mesmo quando o ocupante do slot
// muda. O SSRC é sobrescrito pelo sender (não traduzimos).
//
// Cada slot aceita pacotes apenas do forwarder atual (begin/end), acompanha o
// maior SSN escrito (não o último, evitando regressão com pacotes fora de
// ordem) e descarta pacotes anteriores à fronteira atual (base/guarding).
//
// O timestamp RTP também é remapeado quando a origem muda. Cada publisher
// começa o seu num valor aleatório: sem isso, metade das trocas faria o stream
// voltar no tempo, e o browser descarta todos os frames de um VP8 cujo
// timestamp e PictureID voltaram, keyframes inclusive (vídeo preto).
type ssnTranslator struct {
	mu         sync.Mutex
	current    *forwarder
	lastSSN    uint16 // maior SSN já escrito no slot
	hasWritten bool
	resync     bool
	offset     uint16

	// base é o SSN traduzido do primeiro pacote depois da última fronteira.
	// Enquanto guarding vale, pacotes que cairiam antes dele são descartados.
	base     uint16
	guarding bool

	// Timestamp: tsOffset vale para toda a ocupação do slot; lastTS é o maior
	// já escrito e lastAt o momento em que foi.
	newSource bool
	tsOffset  uint32
	lastTS    uint32
	lastAt    time.Time
}

// Limites do intervalo entre dois ocupantes de um slot, em tempo de mídia. O
// máximo mantém o salto longe de 2^31 (6,6 h a 90 kHz), quando a comparação
// circular o leria como uma volta no tempo.
const (
	minSourceGap = 20 * time.Millisecond
	maxSourceGap = time.Hour
)

// rtpClockRate é o clock do timestamp RTP: 90 kHz em todos os codecs de vídeo
// aceitos, 48 kHz no Opus.
func rtpClockRate(kind string) int64 {
	if isVideoKind(kind) {
		return 90000
	}
	return 48000
}

// translatorGuardWindow limita por quantos SSNs depois da fronteira a checagem
// de base vale. A comparação é circular (16 bits): sem limite, depois de 32768
// pacotes os pacotes novos pareceriam "antes" da base.
const translatorGuardWindow = 1 << 14

// forwardResult diz ao forwarder o que fazer com o pacote traduzido.
type forwardResult int

const (
	forwardWrite forwardResult = iota // escrever no slot
	forwardSkip                       // de antes da fronteira atual: descartar
	forwardStop                       // forwarder substituído: parar sem escrever
)

// begin passa o slot para fwd: só ele traduz pacotes daqui em diante.
func (t *ssnTranslator) begin(fwd *forwarder) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.current = fwd
	t.resync = true
	t.newSource = true
}

// end tira fwd do slot (slot liberado). Depois disso nenhum forwarder
// traduz pacotes até o próximo begin.
func (t *ssnTranslator) end(fwd *forwarder) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == fwd {
		t.current = nil
	}
}

// restart marca uma nova fronteira RTP do mesmo forwarder (keyframe depois de
// espera, volta do mute, resync): o próximo pacote recalcula o offset para
// continuar logo após o maior SSN do slot. Ignorado para um forwarder que já
// não é o atual.
func (t *ssnTranslator) restart(fwd *forwarder) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == fwd {
		t.resync = true
	}
}

// forward traduz o SSN e o timestamp de pkt se fwd ainda for o forwarder do slot e diz se
// o pacote deve ser escrito, descartado (anterior à fronteira atual) ou se o
// forwarder foi substituído e deve parar.
func (t *ssnTranslator) forward(pkt *rtp.Packet, fwd *forwarder) forwardResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current != fwd {
		return forwardStop
	}
	if t.resync {
		t.resync = false
		if !t.hasWritten {
			// Slot novo: mantém o SSN do publisher (offset 0).
			t.offset = 0
		} else {
			// Slot já estava enviando: continua após o maior SSN do slot.
			t.offset = (t.lastSSN + 1) - pkt.Header.SequenceNumber
		}
		t.base = pkt.Header.SequenceNumber + t.offset
		t.guarding = true
	}

	translated := pkt.Header.SequenceNumber + t.offset
	if t.guarding {
		ahead := int16(translated - t.base)
		if ahead < 0 {
			return forwardSkip
		}
		if int(ahead) > translatorGuardWindow {
			t.guarding = false
		}
	}

	now := time.Now()
	if t.newSource {
		t.newSource = false
		t.tsOffset = 0
		if t.hasWritten {
			gap := min(max(now.Sub(t.lastAt), minSourceGap), maxSourceGap)
			ticks := gap.Milliseconds() * rtpClockRate(fwd.kind) / 1000
			t.tsOffset = t.lastTS + uint32(ticks) - pkt.Header.Timestamp
		}
	}

	pkt.Header.SequenceNumber = translated
	pkt.Header.Timestamp += t.tsOffset
	if !t.hasWritten || int16(translated-t.lastSSN) > 0 {
		t.lastSSN = translated
	}
	if !t.hasWritten || int32(pkt.Header.Timestamp-t.lastTS) > 0 {
		t.lastTS = pkt.Header.Timestamp
		t.lastAt = now
	}
	t.hasWritten = true
	return forwardWrite
}
