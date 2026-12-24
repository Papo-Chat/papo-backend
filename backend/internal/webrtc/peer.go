package webrtc

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"papo/internal/models"

	"github.com/google/uuid"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// trackRole classifica as m-lines de vídeo/áudio do offer do cliente. A
// primeira m-line de vídeo é a câmera; a segunda (quando existe) é o screen
// share (seção 5.6 — determinístico, sem depender de label). O mesmo vale
// para áudio: a primeira publicação é o microfone e a segunda, durante a
// transmissão, é o áudio da tela.
type trackRole int

const (
	roleAudio trackRole = iota
	roleCamera
	roleScreen
	roleScreenAudio
)

// isVideoKind indica os kinds que carregam vídeo (precisam de keyframe/PLI).
func isVideoKind(kind string) bool {
	return kind == "video" || kind == "screen"
}

// Peer é a PeerConnection de um usuário em uma sala (D10: 1 peer por usuário
// por sala, não por conexão WS). A PC só existe após o primeiro voice_offer.
//
// Disciplina de lock: p.mu protege o estado do peer (tracks, slots, estado de
// voz, pc). NUNCA segurar p.mu durante chamadas de PC do pion
// (SetRemoteDescription/CreateAnswer/SetLocalDescription/AddTransceiverFromTrack)
// nem durante chamadas do signaler (SendToUser/BroadcastToUsers) — essas são
// feitas com p.mu solto. O worker de renegociação é sequencial por PC (D4), o
// que serializa o signaling sem p.mu.
type pendingVideoSubscription struct {
	pub  *Peer
	kind string
}

type Peer struct {
	m      *Manager
	room   *Room
	userID string

	// id identifica esta entrada na call (um voice_join aceito) e nunca é
	// reutilizado. Vai no voice_joined, voice_leave e em todo evento unicast
	// deste peer, para o cliente distinguir a call atual de uma anterior pela
	// mesma conexão: sair e entrar de novo cria outro Peer, com outro id.
	id string

	mu     sync.Mutex
	pc     *webrtc.PeerConnection
	closed bool
	link   *downlink // criado com a PC; os forwarders guardam o seu

	// signalingClient é o clientID da conexão que originou o signaling da PC
	// (definido pelo voice_offer). voice_answer/ICE/erros de reneg vão só para
	// ela — nunca para todas as conexões do usuário (outras abas/dispositivos).
	signalingClient string

	// tracks recebidas (cliente → servidor)
	audioTrack  *webrtc.TrackRemote
	videoTrack  *webrtc.TrackRemote // câmera
	screenTrack *webrtc.TrackRemote // screen share
	audioSSRC   uint32              // SSRC da track de áudio (registro p/ active speaker)

	// Áudio da tela: faixa própria, separada do microfone. Não entra no
	// active speaker (o SSRC não é registrado) e não é afetada pelo mute.
	screenAudioTrack *webrtc.TrackRemote

	// fanouts: 1 reader por track recebida (kind → fanout). Os subscribers
	// forwardam via o fanout do publisher (nunca chamam ReadRTP diretamente).
	fanouts map[string]*fanout

	// Identidade persistente do MID. Uma vez que um MID vira camera/screen/audio,
	// ele mantém esse papel durante toda a vida da PeerConnection.
	midRole map[string]trackRole

	// MIDs que estão efetivamente publicando no offer atual.
	activeMidRole map[string]trackRole

	// MID ao qual cada TrackRemote armazenada pertence.
	audioMID       string
	videoMID       string
	screenMID      string
	screenAudioMID string

	// slots de envio (servidor → cliente): N vídeo + K áudio (D5) + S áudio
	// de tela. Os slots de áudio de tela só são ocupados por assinatura
	// explícita (track_subscribe kind=screen_audio), como os de vídeo.
	videoSlots       []*slot
	audioSlots       []*slot
	screenAudioSlots []*slot

	// Quantos slots este participante recebe, no máximo. Fixo desde a entrada.
	receiveSlots ReceiveSlots

	// slotsReady vira true quando allocateSlots publicou os slots. Não dá
	// para inferir isso pelo tamanho dos pools: um pool pode ter tamanho 0.
	slotsReady bool

	// Subscribes podem chegar entre voice_joined e o primeiro voice_answer,
	// antes de allocateSlots publicar os slots. Mantemos esses pedidos
	// pendentes para eliminar a corrida de late join.
	pendingVideoSubs map[string]pendingVideoSubscription

	// Estado publicado para a UI. cameraOn/screenSharing só viram true quando
	// a TrackRemote correspondente já existe no SFU; isso impede subscribers
	// de correrem na frente da renegociação e receberem voice-not-found.
	muted         bool
	cameraOn      bool
	screenSharing bool
	screenAudio   bool

	// Intenção enviada pelo cliente ANTES do voice_offer. É separada do estado
	// publicado para que o backend consiga classificar os MIDs sem anunciar
	// mídia que ainda não chegou ao SFU.
	cameraIntent bool
	screenIntent bool

	// publishEpoch muda cada vez que um kind publicado para ou volta: um
	// anúncio de republicação armado numa época anterior não vale mais (ver
	// republish.go).
	publishEpoch map[string]uint64

	audioSet      []string // top-K de áudio atual (p/ detecção de mudança)
	audioRevision uint64   // cálculo de Room.audioSyncsLocked que o definiu

	// routesRevision numera os snapshots de voice_audio_routes e
	// voice_video_routes deste peer (ver VoiceAudioRoutes.Revision).
	routesRevision uint64

	// Alocador de CSRC traduzido por PeerConnection (RFC 3550 / RFC 7667
	// §3.6.2): único entre slots de vídeo e disjunto dos SSRCs desta sessão
	// BUNDLE (locais e remotos).
	routeCSRCNext uint32
	routeCSRCUsed uint32
	// M-lines do último offer cujos candidates ICE não servem para nada (ver
	// redundantICELines).
	redundantICE iceLines

	remoteSSRCs map[uint32]struct{}

	// fila de renegociação (D4): worker sequencial por PC
	renegQueue chan func() error
	renegStop  chan struct{}
}

// newPeer cria o peer sem PeerConnection (a PC nasce no primeiro
// voice_offer) e inicia o worker de renegociação.
func newPeer(m *Manager, room *Room, userID, clientID string) *Peer {
	p := &Peer{
		m:               m,
		room:            room,
		userID:          userID,
		id:              uuid.NewString(),
		signalingClient: clientID,
		routeCSRCNext:   rand.Uint32(),
		receiveSlots:    defaultReceiveSlots(m.cfg),

		muted: true,

		fanouts:          make(map[string]*fanout),
		pendingVideoSubs: make(map[string]pendingVideoSubscription),
		midRole:          make(map[string]trackRole),
		activeMidRole:    make(map[string]trackRole),
		remoteSSRCs:      make(map[uint32]struct{}),
		publishEpoch:     make(map[string]uint64),
		renegQueue:       make(chan func() error, 64),
		renegStop:        make(chan struct{}),
	}
	go p.renegWorker()
	return p
}

func (p *Peer) isMuted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.muted
}

// renegWorker processa a fila de renegociação sequencialmente (D4 — pion não
// serializa CreateOffer/SetLocalDescription/SetRemoteDescription).
func (p *Peer) renegWorker() {
	for {
		select {
		case <-p.renegStop:
			return
		case fn := <-p.renegQueue:
			if err := fn(); err != nil {
				// Renegociação falhou: o cliente vê o erro e pode tentar de novo.
				p.sendError(err)
			}
		}
	}
}

func (p *Peer) audioRoutingSnapshot() (
	muted bool,
	track *webrtc.TrackRemote,
	set []string,
	slots int,
) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return true, nil, nil, 0
	}

	// O áudio da tela tem faixa própria; o mute vale para o microfone mesmo
	// durante a transmissão.
	return p.muted,
		p.trackOfKindLocked("audio"),
		append([]string(nil), p.audioSet...),
		len(p.audioSlots)
}

// enqueue adiciona uma operação de signaling à fila do peer (não bloqueia).
func (p *Peer) enqueue(fn func() error) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrVoiceRoomClosed
	}
	p.mu.Unlock()
	select {
	case p.renegQueue <- fn:
		return nil
	default:
		return ErrVoiceRateLimited
	}
}

// PC retorna a PeerConnection (nil antes do primeiro offer).
func (p *Peer) PC() *webrtc.PeerConnection {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pc
}

// setSignalingClient define a conexão dona do signaling da PC (chamado pelo
// handleOffer). Usado também pelos testes para isolar o roteamento de erros.
func (p *Peer) ownsClient(clientID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return clientID != "" && p.signalingClient == clientID
}

// ownerClientID devolve a conexão dona do signaling deste peer, mesmo depois
// de close(). Serve aos avisos de saída da sala, que precisam chegar a quem
// estava na call depois que o peer já foi fechado.
func (p *Peer) ownerClientID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.signalingClient
}

// sendToOwner envia um evento unicast à conexão dona do signaling deste peer.
// A supressão para peers já encerrados é best-effort (não atômica), pois
// SendToClient ocorre com p.mu solto; peer_id continua sendo a barreira
// autoritativa contra eventos atrasados de uma call anterior.
func (p *Peer) sendToOwner(event any) {
	if p.m.signaler.SendToClient == nil {
		return
	}
	p.mu.Lock()
	closed := p.closed
	clientID := p.signalingClient
	p.mu.Unlock()
	if closed || clientID == "" {
		return
	}
	p.m.signaler.SendToClient(clientID, event)
}

// sendError envia um erro assíncrono de sinalização de voz à conexão dona
// deste peer, escopado por channel_id e peer_id.
func (p *Peer) sendError(err error) {
	if err == nil {
		return
	}
	code := voiceErrorCode(err)
	if code == "" {
		code = CodeVoiceNotFound
	}
	p.sendToOwner(VoiceError{
		Type:      "error",
		Message:   err.Error(),
		Code:      code,
		ChannelID: p.room.channelID,
		PeerID:    p.id,
	})
}

// ensurePC cria a PeerConnection na primeira vez (o worker de renegociação é
// sequencial, então não há corrida na criação). Retorna false se o peer
// fechou.
func (p *Peer) ensurePC() bool {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return false
	}
	existing := p.pc
	p.mu.Unlock()
	if existing != nil {
		return true
	}

	pc, err := p.m.api.NewPeerConnection(webrtc.Configuration{
		ICEServers: p.m.iceServers(),
	})
	if err != nil {
		return false
	}
	link := p.attachDownlink(pc)
	p.setupPCEvents(pc)

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = pc.Close()
		return false
	}
	p.pc = pc
	p.link = link
	return true
}

// handleOffer processa a oferta SDP do cliente (join, screen share ou mais
// slots) e responde com voice_answer + trickle ICE. clientID é a conexão que
// enviou a oferta: ela passa a ser a "dona" do signaling da PC.
func (p *Peer) handleOffer(
	clientID,
	sdp string,
	cameraOn,
	screenOn bool,
) error {
	if !p.ownsClient(clientID) {
		return ErrVoiceNotFound
	}
	if !p.ensurePC() {
		return ErrVoiceRoomClosed
	}
	pc := p.PC()
	if pc == nil {
		return ErrVoiceNotFound
	}

	// Atualiza o mapa mid → papel ANTES do SetRemoteDescription (OnTrack só
	// dispara após ICE/DTLS, mas o mapa já deve estar correto). A conexão que
	// enviou a oferta torna-se a dona do signaling (answer/ICE/erros vão a ela).
	p.mu.Lock()

	previousRoles := cloneTrackRoles(p.midRole)
	previousActive := cloneTrackRoles(p.activeMidRole)

	firstOffer := !p.slotsReady

	p.mu.Unlock()

	roles, activeRoles, err := parseMidRoles(
		sdp,
		previousRoles,
		cameraOn,
		screenOn,
	)
	if err != nil {
		return err
	}

	p.mu.Lock()

	p.midRole = roles
	p.activeMidRole = activeRoles

	cameraStopped := hasRole(previousActive, roleCamera) &&
		!hasRole(activeRoles, roleCamera)

	screenStopped := hasRole(previousActive, roleScreen) &&
		!hasRole(activeRoles, roleScreen)

	screenAudioStopped := hasRole(previousActive, roleScreenAudio) &&
		!hasRole(activeRoles, roleScreenAudio)

	// Voltar num mid conhecido mantém o receiver do pion e não dispara OnTrack:
	// a volta é anunciada pelo RTP novo (ver republish.go).
	restarted := restartedKinds(previousRoles, previousActive, activeRoles)

	p.mu.Unlock()

	offerSSRCs := collectOfferSSRCs(sdp)

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  withoutSimulcast(sdp),
	}); err != nil {
		// Não deixe um SDP rejeitado contaminar o estado.
		p.mu.Lock()
		p.midRole = previousRoles
		p.activeMidRole = previousActive
		p.mu.Unlock()

		return err
	}

	// No primeiro offer não há slot ocupado, logo nem colisão a anunciar.
	collisionUpdates, collisionPLIs := p.replaceOfferSSRCs(offerSSRCs)

	slots, err := p.allocateSlots(pc, receivingMIDs(sdp))
	if err != nil {
		return err
	}

	for kind, stopped := range map[string]bool{
		"video":        cameraStopped,
		"screen":       screenStopped,
		"screen_audio": screenAudioStopped,
	} {
		if stopped {
			p.bumpPublishEpoch(kind)
		}
	}
	for _, kind := range restarted {
		p.bumpPublishEpoch(kind)
		p.armRepublish(kind)
	}

	if cameraStopped {
		p.room.releasePublishedKind(p, "video")
		p.room.setPublishedKind(p, "video", false)
	}

	if screenStopped {
		p.room.releasePublishedKind(p, "screen")
		p.room.setPublishedKind(p, "screen", false)
	}

	if screenAudioStopped {
		p.room.releasePublishedKind(p, "screen_audio")
		p.room.setPublishedKind(p, "screen_audio", false)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return err
	}

	// voice_answer (unicast à conexão dona do signaling) — p.mu solto.
	p.sendToOwner(VoiceAnswer{
		Type:      EventTypeVoiceAnswer,
		ChannelID: p.room.channelID,
		PeerID:    p.id,
		SDP:       answer.SDP,
	})
	if firstOffer || !slots.empty() {
		// Publica os slots só após o voice_answer para que voice_video_routes
		// de assinaturas pendentes nunca chegue antes da SDP que apresenta as
		// tracks ao cliente.
		p.publishSlots(slots)
	}
	if len(collisionUpdates) > 0 {
		p.sendRouteUpdates(collisionUpdates)
		for _, target := range collisionPLIs {
			sendPLIBurst(target.owner.PC(), target.fanout)
		}
	}
	return nil
}

// handleAnswer processa a resposta SDP do cliente a uma renegociação
// iniciada pelo servidor.
func (p *Peer) handleAnswer(sdp string) error {
	pc := p.PC()
	if pc == nil {
		return ErrVoiceNotFound
	}
	return pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	})
}

// noteOfferICE guarda as m-lines cujos candidates serão ignorados.
func (p *Peer) noteOfferICE(redundant iceLines) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.redundantICE = redundant
}

// ignoresICE diz se o candidate é de uma m-line que não terá transporte próprio.
func (p *Peer) ignoresICE(sdpMid string, sdpMLineIndex int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if sdpMid != "" {
		return p.redundantICE.mids[sdpMid]
	}
	return p.redundantICE.indexes[sdpMLineIndex]
}

// addICECandidate entrega um candidate trickle de ICE do cliente à PC.
func (p *Peer) addICECandidate(candidate, sdpMid string, sdpMLineIndex int) error {
	pc := p.PC()
	if pc == nil {
		return ErrVoiceNotFound
	}
	return pc.AddICECandidate(toICECandidateInit(candidate, sdpMid, sdpMLineIndex))
}

// setupPCEvents liga os callbacks da PeerConnection. Os callbacks podem ser
// disparados por goroutines do pion; eles adquirem p.mu (nunca o inverso).
func (p *Peer) setupPCEvents(pc *webrtc.PeerConnection) {
	pc.OnTrack(func(track *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		go drainReceiverRTCP(receiver, track.RID())
		mid := ""
		if tc := receiver.RTPTransceiver(); tc != nil {
			mid = tc.Mid()
		}
		p.onIncomingTrack(track, mid)
	})

	pc.OnICECandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			return
		}
		init := candidate.ToJSON()
		p.sendToOwner(VoiceICECandidate{
			Type:          EventTypeVoiceICECandidate,
			ChannelID:     p.room.channelID,
			PeerID:        p.id,
			Candidate:     init.Candidate,
			SDPMid:        init.SDPMid,
			SDPMLineIndex: intFromU16Ptr(init.SDPMLineIndex),
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			// A última conexão caiu: remove o peer da sala (libera slots,
			// notifica os leitores). disconnected → aguarda recuperação.
			p.room.removePeer(p)
		}
	})
}

// drainReceiverRTCP lê o RTCP de uma track recebida até o receiver fechar. O
// conteúdo não interessa aqui, mas os interceptors do pion só processam o que é
// lido: sem isso os sender reports do publisher são ignorados, os receiver
// reports voltam sem LSR/DLSR e ele não consegue medir o RTT.
func drainReceiverRTCP(receiver *webrtc.RTPReceiver, rid string) {
	for {
		var err error
		if rid != "" {
			_, _, err = receiver.ReadSimulcastRTCP(rid)
		} else {
			_, _, err = receiver.ReadRTCP()
		}
		if err != nil {
			return
		}
	}
}

// onIncomingTrack classifica a track recebida (pelo mid) e a armazena. O
// registro do SSRC (active speaker) é feito SEM p.mu para não criar o ciclo
// de lock p.mu → m.ssrcMu → r.mu → p.mu.
func (p *Peer) onIncomingTrack(track *webrtc.TrackRemote, mid string) {
	trackSSRC := uint32(track.SSRC())

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}

	// O primeiro pacote pode chegar depois do offer que desligou a mídia. O pion
	// não anuncia a track de novo, então ela é guardada para quando religarem; só
	// o que está ligado é publicado. A exceção é outra m-line já ter assumido o
	// papel: a track dela não pode ser trocada pela atrasada.
	role, known := p.midRole[mid]
	active, isActive := p.activeMidRole[mid]
	if !known || ((!isActive || active != role) && hasRole(p.activeMidRole, role)) {
		p.mu.Unlock()
		return
	}
	epoch := p.publishEpoch[publishedKindOf(role)]

	var newSSRC, oldSSRC uint32
	var oldFanout *fanout
	switch role {
	case roleAudio:
		oldFanout = p.fanouts["audio"]

		p.audioTrack = track
		p.audioMID = mid

		newSSRC = trackSSRC
		oldSSRC = p.audioSSRC
		p.audioSSRC = newSSRC

	case roleCamera:
		oldFanout = p.fanouts["video"]

		p.videoTrack = track
		p.videoMID = mid

	case roleScreen:
		oldFanout = p.fanouts["screen"]

		p.screenTrack = track
		p.screenMID = mid

	case roleScreenAudio:
		oldFanout = p.fanouts["screen_audio"]

		// O SSRC NÃO é registrado no active speaker: som da transmissão não
		// conta como o usuário falando.
		p.screenAudioTrack = track
		p.screenAudioMID = mid
	}
	p.mu.Unlock()

	if collisionUpdates, collisionPLIs := p.rotateCollidingVideoSlots(trackSSRC); len(collisionUpdates) > 0 {
		p.sendRouteUpdates(collisionUpdates)
		for _, target := range collisionPLIs {
			sendPLIBurst(target.owner.PC(), target.fanout)
		}
	}

	if oldFanout != nil && oldFanout.track != track {
		oldFanout.destroy()
	}

	if newSSRC != 0 {
		// Registra antes de iniciar ReadRTP para não perder os primeiros levels.
		p.m.registerSSRC(newSSRC, p)
		if oldSSRC != 0 && oldSSRC != newSSRC {
			p.m.unregisterSSRC(oldSSRC, p)
		}

		// close() pode ter rodado entre o unlock acima e o registro: ele já
		// removeu o SSRC antigo e não vê o novo. Sem desfazer aqui, o registro
		// ficaria apontando para um peer fechado (e o manteria vivo).
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			p.m.unregisterSSRC(newSSRC, p)
			return
		}
	}

	if role == roleAudio {
		// P0: o active-speaker depende de ReadRTP. O reader precisa existir mesmo
		// sem subscribers, senão scores/top-K nunca nascem.
		_ = p.fanoutFor("audio", track)
		p.room.syncAudio()
		return
	}
	// Só anuncia depois que a track está armazenada, e portanto Subscribe já pode
	// passar em hasActiveTrack: o evento de estado é um sinal de "track pronta",
	// não apenas de intenção de publicar.
	kind := publishedKindOf(role)
	_ = p.fanoutFor(kind, track)
	p.announceTrack(kind, epoch, track)
}

// announceTrack anuncia kind como publicado e religa os slots que o assinam, se
// nada mudou desde epoch e track ainda é a do kind. A checagem roda sob o lock que
// a parada usa: uma parada que chega depois desmarca, e uma que chegou antes vence.
func (p *Peer) announceTrack(kind string, epoch uint64, track *webrtc.TrackRemote) {
	current := false
	p.room.changeState(p, func() bool {
		current = !p.closed && p.publishEpoch[kind] == epoch && p.trackOfKindLocked(kind) == track
		return current && p.setPublishedLocked(kind, true)
	})
	if current {
		p.room.rebindPublishedTrack(p, kind, track)
	}
}

// slotPoolLocked retorna o pool de slots usado para o kind assinável: vídeo e
// screen dividem os slots de vídeo; o áudio da tela tem os seus. O caller
// segura p.mu.
func (p *Peer) slotPoolLocked(kind string) []*slot {
	if kind == "screen_audio" {
		return p.screenAudioSlots
	}
	return p.videoSlots
}

// rebindSlot troca a track de origem dos slots que já forwardam (pub, kind),
// quando o publisher republica a track em uma renegociação.
func (p *Peer) rebindSlot(pub *Peer, kind string, track *webrtc.TrackRemote) {
	p.mu.Lock()
	hasSlot := false
	for _, s := range p.slotPoolLocked(kind) {
		if s.owner == pub && s.kind == kind {
			hasSlot = true
			break
		}
	}
	p.mu.Unlock()
	if !hasSlot {
		return
	}

	fanout := pub.fanoutFor(kind, track)
	if fanout == nil {
		return
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	before := p.slotRoutesLocked(routeScopeForKind(kind))
	rebound := false
	for _, s := range p.slotPoolLocked(kind) {
		if s.owner == pub && s.kind == kind && s.src != track {
			s.assignWithFanout(pub, kind, track, fanout)
			rebound = true
		}
	}
	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)

	if rebound && isVideoKind(kind) {
		sendPLIBurst(pub.PC(), fanout)
	}
}

// allocateSlots cria os slots de envio nas m-lines deste offer em que o cliente
// recebe (receiving), até o combinado para ele (receiveSlots). Um slot sem
// m-line seria ocupado como os outros, e a voz ou o vídeo colocado nele nunca
// chegaria. Um offer posterior com mais m-lines completa os que faltam.
//
// A ordem importa: o AddTrack do pion usa os transceivers na ordem das m-lines
// do offer, então as primeiras m-lines de áudio ficam com o microfone dos
// participantes e as seguintes com o áudio das transmissões. As chamadas
// AddTrack são feitas SEM p.mu; os slots são publicados por publishSlots após o
// voice_answer.
func (p *Peer) allocateSlots(pc *webrtc.PeerConnection, receiving map[string]bool) (newSlots, error) {
	p.mu.Lock()
	haveVideo, haveAudio, haveScreenAudio := len(p.videoSlots), len(p.audioSlots), len(p.screenAudioSlots)
	p.mu.Unlock()

	videoLines, audioLines := 0, 0
	for _, transceiver := range pc.GetTransceivers() {
		if transceiver.Sender() != nil || !receiving[transceiver.Mid()] {
			continue
		}
		if transceiver.Kind() == webrtc.RTPCodecTypeVideo {
			videoLines++
		} else {
			audioLines++
		}
	}
	video := min(p.receiveSlots.Video-haveVideo, videoLines)
	audio := min(p.receiveSlots.Audio-haveAudio, audioLines)
	screenAudio := min(p.receiveSlots.ScreenAudio-haveScreenAudio, audioLines-audio)

	videoCodec := p.m.api.videoCodec.RTPCodecCapability
	audioCodec := webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeOpus,
		ClockRate: 48000,
		Channels:  2,
	}

	var (
		slots newSlots
		err   error
	)
	if slots.video, err = p.addSlots(pc, videoCodec, "papo-video", haveVideo, video); err != nil {
		return newSlots{}, err
	}
	if slots.audio, err = p.addSlots(pc, audioCodec, "papo-audio", haveAudio, audio); err != nil {
		return newSlots{}, err
	}
	if slots.screenAudio, err = p.addSlots(pc, audioCodec, "papo-screen-audio", haveScreenAudio, screenAudio); err != nil {
		return newSlots{}, err
	}
	return slots, nil
}

// newSlots são os slots criados por um offer, ainda não publicados.
type newSlots struct {
	video, audio, screenAudio []*slot
}

func (n newSlots) empty() bool {
	return len(n.video)+len(n.audio)+len(n.screenAudio) == 0
}

// addSlots cria count slots de uma faixa placeholder cada (D5), numerados a
// partir de first.
func (p *Peer) addSlots(
	pc *webrtc.PeerConnection,
	codec webrtc.RTPCodecCapability,
	stream string,
	first, count int,
) ([]*slot, error) {
	slots := make([]*slot, 0, max(count, 0))
	for i := first; i < first+count; i++ {
		track, err := webrtc.NewTrackLocalStaticRTP(codec, fmt.Sprintf("%s-%d", stream, i), stream)
		if err != nil {
			return nil, err
		}
		sender, err := pc.AddTrack(track)
		if err != nil {
			return nil, err
		}
		s := &slot{
			peer:   p,
			sender: sender,
			local:  track,
			ssrc:   senderSSRC(sender),
		}
		s.startRTCPFeedback()
		slots = append(slots, s)
	}
	return slots, nil
}

func senderSSRC(sender *webrtc.RTPSender) uint32 {
	if sender == nil {
		return 0
	}
	if encodings := sender.GetParameters().Encodings; len(encodings) > 0 {
		return uint32(encodings[0].SSRC)
	}
	return 0
}

func (p *Peer) publishSlots(slots newSlots) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.videoSlots = append(p.videoSlots, slots.video...)
	p.audioSlots = append(p.audioSlots, slots.audio...)
	p.screenAudioSlots = append(p.screenAudioSlots, slots.screenAudio...)
	p.slotsReady = true

	pending := make([]pendingVideoSubscription, 0, len(p.pendingVideoSubs))
	for _, sub := range p.pendingVideoSubs {
		pending = append(pending, sub)
	}
	p.pendingVideoSubs = make(map[string]pendingVideoSubscription)
	p.mu.Unlock()

	// Processa os subscribes que chegaram antes de publicar os slots.
	for _, sub := range pending {
		if err := p.assignSlot(sub.pub, sub.kind); err != nil {
			p.sendError(err)
		}
	}
	p.room.syncAudio()
}

// trackOfKind retorna a track recebida do peer para o kind
// (video/screen/audio/screen_audio).
func (p *Peer) trackOfKind(kind string) *webrtc.TrackRemote {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.trackOfKindLocked(kind)
}

func (p *Peer) trackOfKindLocked(kind string) *webrtc.TrackRemote {
	switch kind {
	case "video":
		if p.videoTrack == nil {
			return nil
		}
		if p.activeMidRole[p.videoMID] != roleCamera {
			return nil
		}
		return p.videoTrack

	case "screen":
		if p.screenTrack == nil {
			return nil
		}
		if p.activeMidRole[p.screenMID] != roleScreen {
			return nil
		}
		return p.screenTrack

	case "screen_audio":
		if p.screenAudioTrack == nil {
			return nil
		}
		if p.activeMidRole[p.screenAudioMID] != roleScreenAudio {
			return nil
		}
		return p.screenAudioTrack

	case "audio":
		if p.audioTrack == nil {
			return nil
		}
		if p.activeMidRole[p.audioMID] != roleAudio {
			return nil
		}
		return p.audioTrack
	}

	return nil
}

// AudioTrack retorna a track de áudio (mic) do peer.
func (p *Peer) AudioTrack() *webrtc.TrackRemote {
	return p.trackOfKind("audio")
}

// hasActiveTrack indica se o peer está publicando a track do kind.
func (p *Peer) hasActiveTrack(kind string) bool {
	return p.trackOfKind(kind) != nil
}

// fanoutFor retorna o fanout (reader único) da track do kind, criando sob
// demanda. O caller NÃO pode estar segurando p.mu (adquire internamente) — os
// callers resolvem o fanout ANTES de segurar o lock do subscriber (evita
// subscriber.mu → publisher.mu).
//
// Se a track do kind mudou (renegociação), o fanout antigo é destruído e um
// novo é criado para a track nova. Retorna nil quando o peer já fechou ou track
// não é mais a do kind: quem a resolveu antes da troca destruiria o fanout novo
// e calaria todos os que já o ouvem.
func (p *Peer) fanoutFor(kind string, track *webrtc.TrackRemote) *fanout {
	if track == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.storedTrackLocked(kind) != track {
		return nil
	}
	if f := p.fanouts[kind]; f != nil && f.track == track {
		return f
	}
	if old := p.fanouts[kind]; old != nil {
		old.destroy()
	}
	f := newFanout(track)
	p.fanouts[kind] = f

	// Toda track é lida desde que chega, mesmo sem subscribers. O active speaker
	// depende disso no áudio, e os interceptors do pion só veem o que é lido: os
	// pacotes de um vídeo que ninguém assiste sairiam no feedback TWCC como
	// perdidos e derrubariam a estimativa de banda do publisher. Quem assina
	// depois recebe um keyframe novo, pedido por assignSlot e pelo forwarder.
	f.start()

	return f
}

// storedTrackLocked retorna a última track recebida do kind, publicando ou não
// (compare com trackOfKindLocked). O caller segura p.mu.
func (p *Peer) storedTrackLocked(kind string) *webrtc.TrackRemote {
	switch kind {
	case "video":
		return p.videoTrack
	case "screen":
		return p.screenTrack
	case "screen_audio":
		return p.screenAudioTrack
	case "audio":
		return p.audioTrack
	}
	return nil
}

// stopAllFanouts destrói todos os fanouts do peer (chamado em close).
func (p *Peer) stopAllFanouts() {
	p.mu.Lock()
	fanouts := make([]*fanout, 0, len(p.fanouts))
	for _, f := range p.fanouts {
		fanouts = append(fanouts, f)
	}
	p.fanouts = make(map[string]*fanout)
	p.mu.Unlock()
	for _, f := range fanouts {
		f.destroy()
	}
}

func videoSubscriptionKey(pubID, kind string) string {
	return pubID + ":" + kind
}

// subscribeTrack assina uma track explícita do publisher (video, screen ou
// screen_audio). Aceita também o período entre voice_joined e allocateSlots:
// sem isso, "slots ainda não criados" era interpretado como "sala cheia".
func (p *Peer) subscribeTrack(pub *Peer, kind string) error {
	if pub == nil {
		return ErrVoiceNotFound
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrVoiceRoomClosed
	}
	if !p.slotsReady {
		p.pendingVideoSubs[videoSubscriptionKey(pub.userID, kind)] = pendingVideoSubscription{
			pub:  pub,
			kind: kind,
		}
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	return p.assignSlot(pub, kind)
}

// assignSlot faz o subscriber começar a receber a track do publisher em um
// slot do pool do kind (D5). Sem slot livre → ErrVoiceRoomFull.
func (p *Peer) assignSlot(pub *Peer, kind string) error {
	track := pub.trackOfKind(kind)
	if track == nil {
		return ErrVoiceNotFound
	}

	pubPC := pub.PC()

	fanout := pub.fanoutFor(kind, track)
	if fanout == nil {
		return ErrVoiceNotFound
	}

	p.mu.Lock()

	if p.closed {
		p.mu.Unlock()
		return ErrVoiceRoomClosed
	}

	slot := p.findSlotFor(pub, kind)
	if slot == nil {
		p.mu.Unlock()
		return ErrVoiceRoomFull
	}

	before := p.slotRoutesLocked(routeScopeForKind(kind))
	slot.assignWithFanout(pub, kind, track, fanout)
	updates := p.routeUpdatesLocked(before)

	p.mu.Unlock()

	// O publisher pode ter saído desde que a track foi resolvida. removePeer o
	// tira da sala antes de liberar os slots que ele ocupa: ou este já foi
	// liberado, ou a saída é visível aqui. Sem isso o slot ficaria preso a um
	// peer fechado até o fim da call.
	if p.room.peer(pub.userID) != pub {
		p.releaseFrom(pub, kind)
		return ErrVoiceNotFound
	}

	p.sendRouteUpdates(updates)

	if isVideoKind(kind) {
		// Pion chamada com p.mu solto. Um pequeno burst melhora a recuperação
		// quando o primeiro PLI coincide com a ativação do encoder/browser.
		sendPLIBurst(pubPC, fanout)
	}

	return nil
}

// findSlotFor retorna o slot para (owner, kind) no pool do kind: o slot já
// ocupado por (owner, kind) [reassign] ou um slot livre. Nil quando não há (o
// caller segura peer.mu).
func (p *Peer) findSlotFor(owner *Peer, kind string) *slot {
	pool := p.slotPoolLocked(kind)
	for _, s := range pool {
		if s.owner == owner && s.kind == kind {
			return s
		}
	}
	for _, s := range pool {
		if s.owner == nil {
			return s
		}
	}
	return nil
}

// releaseSlot para de forwardar a track do publisher (o slot fica vazio). Vale
// para o usuário, não para uma entrada dele na call.
func (p *Peer) releaseSlot(pubID, kind string) {
	p.mu.Lock()
	before := p.slotRoutesLocked(routeScopeForKind(kind))
	delete(p.pendingVideoSubs, videoSubscriptionKey(pubID, kind))
	for _, s := range p.slotPoolLocked(kind) {
		if s.owner != nil && s.owner.userID == pubID && s.kind == kind {
			s.release()
		}
	}
	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)
}

// audioRoutesLocked lista as rotas de áudio do subscriber: os slots de
// microfone (kind "audio") e os de áudio de transmissão (kind
// "screen_audio"). O caller segura p.mu.
func (p *Peer) audioRoutesLocked() []VoiceAudioRoute {
	routes := make([]VoiceAudioRoute, 0, len(p.audioSlots)+len(p.screenAudioSlots))
	for _, s := range p.audioSlots {
		if s == nil || s.local == nil || s.owner == nil {
			continue
		}
		routes = append(routes, VoiceAudioRoute{
			TrackID: s.local.ID(),
			UserID:  s.owner.userID,
			Kind:    "audio",
		})
	}
	for _, s := range p.screenAudioSlots {
		if s == nil || s.local == nil || s.owner == nil {
			continue
		}
		routes = append(routes, VoiceAudioRoute{
			TrackID: s.local.ID(),
			UserID:  s.owner.userID,
			Kind:    "screen_audio",
		})
	}
	return routes
}

func sameAudioRoutes(a, b []VoiceAudioRoute) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

const maxOfferSSRCs = 64

type pliTarget struct {
	owner  *Peer
	fanout *fanout
}

// collectOfferSSRCs extrai até maxOfferSSRCs valores únicos de a=ssrc:<id>
// das m-lines publicadoras (sendonly/sendrecv) de um offer SDP do cliente,
// evitando colisões com o namespace CSRC da sessão BUNDLE antes de OnTrack
// sem permitir que offers repetidos inflem o estado do peer.
func collectOfferSSRCs(raw string) []uint32 {
	var desc sdp.SessionDescription
	if err := desc.UnmarshalString(normalizeSDP(raw)); err != nil {
		return nil
	}
	seen := make(map[uint32]struct{})
	var out []uint32
	for _, media := range desc.MediaDescriptions {
		if !mediaPublishes(media) {
			continue
		}
		for _, attr := range media.Attributes {
			if attr.Key != "ssrc" {
				continue
			}
			head, _, _ := strings.Cut(attr.Value, " ")
			v, err := strconv.ParseUint(head, 10, 32)
			if err != nil || v == 0 {
				continue
			}
			id := uint32(v)
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
			if len(out) >= maxOfferSSRCs {
				return out
			}
		}
	}
	return out
}

// replaceOfferSSRCs substitui o conjunto limitado de SSRCs declarados pelo
// offer atual do peer (no máximo maxOfferSSRCs entradas) e rotaciona qualquer
// slot de vídeo de saída cujo CSRC ativo colida com os SSRCs recém-anunciados.
func (p *Peer) replaceOfferSSRCs(ssrcs []uint32) ([]any, []pliTarget) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil
	}
	if len(ssrcs) == 0 {
		p.remoteSSRCs = nil
		return nil, nil
	}
	limit := len(ssrcs)
	if limit > maxOfferSSRCs {
		limit = maxOfferSSRCs
	}
	next := make(map[uint32]struct{}, limit)
	for _, ssrc := range ssrcs {
		if ssrc == 0 {
			continue
		}
		next[ssrc] = struct{}{}
		if len(next) >= maxOfferSSRCs {
			break
		}
	}
	p.remoteSSRCs = next
	return p.rotateCollidingVideoSlotsLocked(ssrcs)
}

// rotateCollidingVideoSlots verifica se algum SSRC recém-recebido (ex.: via
// OnTrack) colide com o CSRC ativo de um slot de vídeo de saída e rotaciona
// apenas os slots afetados.
func (p *Peer) rotateCollidingVideoSlots(ssrcs ...uint32) ([]any, []pliTarget) {
	if len(ssrcs) == 0 {
		return nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil
	}
	return p.rotateCollidingVideoSlotsLocked(ssrcs)
}

func (p *Peer) rotateCollidingVideoSlotsLocked(ssrcs []uint32) ([]any, []pliTarget) {
	var colliding map[uint32]struct{}
	for _, ssrc := range ssrcs {
		if ssrc == 0 {
			continue
		}
		for _, s := range p.videoSlots {
			if s != nil && s.owner != nil && s.fwd != nil && s.fwd.routeID == ssrc {
				if colliding == nil {
					colliding = make(map[uint32]struct{})
				}
				colliding[ssrc] = struct{}{}
			}
		}
	}
	if len(colliding) == 0 {
		return nil, nil
	}
	before := p.slotRoutesLocked(routeScopeVideo)
	var plis []pliTarget
	for _, s := range p.videoSlots {
		if s == nil || s.owner == nil || s.fwd == nil || s.fwd.fanout == nil {
			continue
		}
		if _, hit := colliding[s.fwd.routeID]; !hit {
			continue
		}
		s.assignWithFanout(s.owner, s.kind, s.src, s.fwd.fanout)
		plis = append(plis, pliTarget{owner: s.owner, fanout: s.fwd.fanout})
	}
	return p.routeUpdatesLocked(before), plis
}

// nextVideoRouteCSRCLocked aloca um CSRC traduzido único nesta PeerConnection
// para uma época de atribuição de vídeo (RFC 3550 / RFC 7667 §3.6.2). Pula 0 e
// qualquer SSRC local ou remoto conhecido desta sessão BUNDLE; retorna 0 em
// exaustão (fail-closed). O caller segura p.mu.
func (p *Peer) nextVideoRouteCSRCLocked() uint32 {
	for p.routeCSRCUsed < ^uint32(0) {
		p.routeCSRCUsed++
		p.routeCSRCNext++
		candidate := p.routeCSRCNext
		if candidate == 0 || p.usesSSRCLocked(candidate) {
			continue
		}
		return candidate
	}
	return 0
}

func remoteTrackSSRC(track *webrtc.TrackRemote) uint32 {
	if track == nil {
		return 0
	}
	return uint32(track.SSRC())
}

func (p *Peer) usesSSRCLocked(id uint32) bool {
	if id == p.audioSSRC ||
		id == remoteTrackSSRC(p.videoTrack) ||
		id == remoteTrackSSRC(p.screenTrack) ||
		id == remoteTrackSSRC(p.screenAudioTrack) {
		return true
	}
	if _, ok := p.remoteSSRCs[id]; ok {
		return true
	}
	for _, s := range p.videoSlots {
		if s != nil && s.ssrc == id {
			return true
		}
	}
	for _, s := range p.audioSlots {
		if s != nil && s.ssrc == id {
			return true
		}
	}
	for _, s := range p.screenAudioSlots {
		if s != nil && s.ssrc == id {
			return true
		}
	}
	return false
}

func (p *Peer) videoRoutesLocked() []VoiceVideoRoute {
	routes := make([]VoiceVideoRoute, 0, len(p.videoSlots))
	for _, s := range p.videoSlots {
		if s == nil || s.local == nil || s.owner == nil {
			continue
		}
		route := VoiceVideoRoute{
			TrackID: s.local.ID(),
			UserID:  s.owner.userID,
			Kind:    s.kind,
			Paused:  s.paused,
		}
		if s.fwd != nil && s.fwd.routeID != 0 {
			route.RTPRouteID = s.fwd.routeID
		}
		routes = append(routes, route)
	}
	return routes
}

func sameVideoRoutes(a, b []VoiceVideoRoute) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type routeScope uint8

const (
	routeScopeAudio routeScope = 1 << iota
	routeScopeVideo
	routeScopeAll = routeScopeAudio | routeScopeVideo
)

func routeScopeForKind(kind string) routeScope {
	if isVideoKind(kind) {
		return routeScopeVideo
	}
	return routeScopeAudio
}

// slotRoutes guarda o recorte de rotas de antes de uma mudança de slots, para
// routeUpdatesLocked comparar e emitir apenas o domínio afetado.
type slotRoutes struct {
	scope routeScope
	audio []VoiceAudioRoute
	video []VoiceVideoRoute
}

func (p *Peer) slotRoutesLocked(scope routeScope) slotRoutes {
	out := slotRoutes{scope: scope}
	if scope&routeScopeAudio != 0 {
		out.audio = p.audioRoutesLocked()
	}
	if scope&routeScopeVideo != 0 {
		out.video = p.videoRoutesLocked()
	}
	return out
}

// routeUpdatesLocked compara as rotas atuais com before e devolve os
// snapshots a enviar, já numerados. A revision é tirada sob p.mu, na mesma
// ordem em que as mudanças aconteceram; o envio fica para depois de soltar o
// lock (sendRouteUpdates). Rotas iguais não geram snapshot.
func (p *Peer) routeUpdatesLocked(before slotRoutes) []any {
	var updates []any
	if before.scope&routeScopeAudio != 0 {
		if audio := p.audioRoutesLocked(); !sameAudioRoutes(before.audio, audio) {
			p.routesRevision++
			updates = append(updates, VoiceAudioRoutes{
				Type:      EventTypeVoiceAudioRoutes,
				ChannelID: p.room.channelID,
				PeerID:    p.id,
				Revision:  p.routesRevision,
				Routes:    audio,
			})
		}
	}
	if before.scope&routeScopeVideo != 0 {
		if video := p.videoRoutesLocked(); !sameVideoRoutes(before.video, video) {
			p.routesRevision++
			updates = append(updates, VoiceVideoRoutes{
				Type:      EventTypeVoiceVideoRoutes,
				ChannelID: p.room.channelID,
				PeerID:    p.id,
				Revision:  p.routesRevision,
				Routes:    video,
			})
		}
	}
	return updates
}

// sendRouteUpdates envia os snapshots de routeUpdatesLocked (p.mu solto).
func (p *Peer) sendRouteUpdates(updates []any) {
	for _, update := range updates {
		p.sendToOwner(update)
	}
}

// releaseAllFrom libera todos os slots do subscriber que forwardam do
// publisher (vídeo + áudio) e cancela as assinaturas pendentes dele — usado
// quando o publisher sai da sala.
func (p *Peer) releaseAllFrom(pub *Peer) {
	if pub == nil {
		return
	}
	p.mu.Lock()
	before := p.slotRoutesLocked(routeScopeAll)
	for key, sub := range p.pendingVideoSubs {
		if sub.pub == pub {
			delete(p.pendingVideoSubs, key)
		}
	}
	for _, s := range p.videoSlots {
		if s.owner == pub {
			s.release()
		}
	}
	for _, s := range p.audioSlots {
		if s.owner == pub {
			s.release()
		}
	}
	for _, s := range p.screenAudioSlots {
		if s.owner == pub {
			s.release()
		}
	}
	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)
}

// releaseFrom libera os slots do subscriber que forwardam (pub, kind) — usado
// quando o publisher para de publicar aquele kind.
func (p *Peer) releaseFrom(pub *Peer, kind string) {
	if pub == nil {
		return
	}

	p.mu.Lock()
	before := p.slotRoutesLocked(routeScopeForKind(kind))
	delete(p.pendingVideoSubs, videoSubscriptionKey(pub.userID, kind))
	for _, s := range p.slotPoolLocked(kind) {
		if s.owner == pub && s.kind == kind {
			s.release()
		}
	}
	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)
}

// setAudioSet atualiza o conjunto de áudio do subscriber.
//
// Publishers que continuam no conjunto permanecem no mesmo slot.
// Uma mudança na ordem do ranking não deve reassociar todos os slots.
// Um cálculo mais antigo que o já aplicado é ignorado.
func (p *Peer) setAudioSet(
	revision uint64,
	set []string,
	owners []*Peer,
	tracks []*webrtc.TrackRemote,
) {
	// Resolve fanouts antes de pegar p.mu para evitar:
	// subscriber.mu -> publisher.mu
	fanouts := make([]*fanout, len(owners))

	for i := range owners {
		if i >= len(tracks) {
			continue
		}

		if owners[i] == nil || tracks[i] == nil {
			continue
		}

		fanouts[i] = owners[i].fanoutFor("audio", tracks[i])
	}

	p.mu.Lock()

	if p.closed {
		p.mu.Unlock()
		return
	}
	if revision < p.audioRevision {
		p.mu.Unlock()
		return
	}
	p.audioRevision = revision
	before := p.slotRoutesLocked(routeScopeAudio)

	// Não mantenha referência à slice do caller.
	p.audioSet = append(p.audioSet[:0], set...)

	// Publisher -> índice no conjunto desejado.
	desired := make(map[*Peer]int, len(owners))

	for i, owner := range owners {
		if owner == nil {
			continue
		}

		if i >= len(tracks) {
			continue
		}

		if tracks[i] == nil || fanouts[i] == nil {
			continue
		}

		desired[owner] = i
	}

	assigned := make(map[*Peer]bool, len(desired))

	// Primeiro preserva os slots atuais.
	for _, s := range p.audioSlots {
		if s.owner == nil {
			continue
		}

		owner := s.owner

		idx, wanted := desired[owner]
		if !wanted {
			s.release()
			continue
		}

		// Segurança contra slot duplicado para o mesmo publisher.
		if assigned[owner] {
			s.release()
			continue
		}

		assigned[owner] = true

		// Mesmo publisher, mesma track e mesmo reader: não mexe no slot.
		if s.src == tracks[idx] && s.fwd != nil && s.fwd.fanout == fanouts[idx] {
			continue
		}

		// Publisher permanece, mas a TrackRemote mudou.
		s.assignWithFanout(
			owner,
			"audio",
			tracks[idx],
			fanouts[idx],
		)
	}

	// Agora aloca apenas publishers novos.
	for i, owner := range owners {
		if owner == nil {
			continue
		}

		if i >= len(tracks) {
			continue
		}

		if tracks[i] == nil || fanouts[i] == nil {
			continue
		}

		if assigned[owner] {
			continue
		}

		var free *slot

		for _, s := range p.audioSlots {
			if s.owner == nil {
				free = s
				break
			}
		}

		if free == nil {
			break
		}

		free.assignWithFanout(
			owner,
			"audio",
			tracks[i],
			fanouts[i],
		)

		assigned[owner] = true
	}

	updates := p.routeUpdatesLocked(before)
	p.mu.Unlock()

	p.sendRouteUpdates(updates)
}

// requestKeyframe pede ao peer um keyframe da track do fanout.
func (p *Peer) requestKeyframe(f *fanout) {
	if p != nil {
		f.requestKeyframe(p.PC())
	}
}

// sendPLIBurst pede um keyframe e repete o pedido, mas só enquanto alguém ainda o
// espera: cada um a mais vai inteiro para todos os espectadores, e num link justo
// enche a fila em que a voz também está.
func sendPLIBurst(pc *webrtc.PeerConnection, fanout *fanout) {
	if pc == nil || fanout == nil {
		return
	}
	fanout.requestKeyframe(pc)
	go func() {
		for _, delay := range []time.Duration{250 * time.Millisecond, time.Second} {
			time.Sleep(delay)
			if pc.ConnectionState() == webrtc.PeerConnectionStateClosed ||
				pc.ConnectionState() == webrtc.PeerConnectionStateFailed ||
				!fanout.needsKeyframe() {
				return
			}
			fanout.requestKeyframe(pc)
		}
	}()
}

func (p *Peer) mediaIntent() (cameraOn, screenOn bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.cameraIntent, p.screenIntent
}

func (p *Peer) updateMediaIntent(cameraOn, screenSharing *bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if cameraOn != nil {
		p.cameraIntent = *cameraOn
	}
	if screenSharing != nil {
		p.screenIntent = *screenSharing
	}
}

// setPublishedLocked marca o kind como publicado ou não e diz se mudou. Roda em
// Room.changeState.
func (p *Peer) setPublishedLocked(kind string, on bool) bool {
	var published *bool
	switch kind {
	case "video":
		published = &p.cameraOn
	case "screen":
		published = &p.screenSharing
	case "screen_audio":
		published = &p.screenAudio
	default:
		return false
	}
	changed := *published != on
	*published = on
	return changed
}

// stateLocked monta o estado de voz do peer (o caller segura p.mu).
func (p *Peer) stateLocked() models.VoiceState {
	return models.VoiceState{
		UserID:        p.userID,
		Muted:         p.muted,
		CameraOn:      p.cameraOn,
		ScreenSharing: p.screenSharing,
		ScreenAudio:   p.screenAudio,
	}
}

// state retorna o estado de voz do peer (p/ voice_joined e voice_state_update).
func (p *Peer) state() models.VoiceState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stateLocked()
}

// close fecha a PeerConnection e para o worker de renegociação (idempotente).
func (p *Peer) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	close(p.renegStop)
	pc := p.pc
	p.pc = nil
	audioSSRC := p.audioSSRC
	p.audioSSRC = 0
	// Os forwarders de quem sai param aqui: nos fanouts dos outros, eles
	// continuariam copiando cada pacote até o publisher parar.
	for _, pool := range [][]*slot{p.videoSlots, p.audioSlots, p.screenAudioSlots} {
		for _, s := range pool {
			s.release()
		}
	}
	p.mu.Unlock()

	// Encerra os fanouts (readers únicos das tracks) ANTES de fechar a PC:
	// destrói os forwarders e libera os readers.
	p.stopAllFanouts()

	if audioSSRC != 0 {
		p.m.unregisterSSRC(audioSSRC, p)
	}
	if pc != nil {
		_ = pc.Close()
	}
}

// hasRole indica se o mapa mid→papel contém o papel.
func hasRole(roles map[string]trackRole, role trackRole) bool {
	for _, r := range roles {
		if r == role {
			return true
		}
	}
	return false
}

// intFromU16Ptr converte *uint16 → *int (para o shape do voice_ice_candidate).
func intFromU16Ptr(v *uint16) *int {
	if v == nil {
		return nil
	}
	i := int(*v)
	return &i
}

func cloneTrackRoles(src map[string]trackRole) map[string]trackRole {
	dst := make(map[string]trackRole, len(src))

	for mid, role := range src {
		dst[mid] = role
	}

	return dst
}
