package webrtc

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"papo/internal/config"
	"papo/internal/utils"

	"golang.org/x/time/rate"
)

// Erros de domínio dos eventos de voz. O websocket/client.go mapeia cada um
// para o código de erro do evento `error` (seção 7 do plano).
var (
	ErrVoiceNotFound         = errors.New("usuário não está na sala de voz")
	ErrVoiceForbidden        = errors.New("sem permissão para a sala de voz")
	ErrVoiceRoomFull         = errors.New("sala de voz cheia")
	ErrVoiceAlreadyInRoom    = errors.New("usuário já está na sala de voz")
	ErrVoiceCodecUnsupported = errors.New("codec de vídeo não suportado na sala")
	ErrVoiceInvalidSDP       = errors.New("SDP inválido")
	ErrVoiceRateLimited      = errors.New("muitos eventos de voz")
	ErrVoiceRoomClosed       = errors.New("sala de voz encerrada")
)

// voiceErrorCode mapeia um erro de domínio para o código do evento `error`.
func voiceErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrVoiceNotFound):
		return CodeVoiceNotFound
	case errors.Is(err, ErrVoiceForbidden):
		return CodeVoiceForbidden
	case errors.Is(err, ErrVoiceRoomFull):
		return CodeVoiceRoomFull
	case errors.Is(err, ErrVoiceAlreadyInRoom):
		return CodeVoiceAlreadyInRoom
	case errors.Is(err, ErrVoiceCodecUnsupported):
		return CodeVoiceCodecUnsupported
	case errors.Is(err, ErrVoiceInvalidSDP):
		return CodeVoiceInvalidSDP
	case errors.Is(err, ErrVoiceRateLimited):
		return CodeVoiceRateLimited
	case errors.Is(err, ErrVoiceRoomClosed):
		return CodeVoiceRoomClosed
	default:
		return ""
	}
}

// ErrorCode expõe o mapeamento erro de domínio -> código do evento `error`
// para a camada de transporte (websocket), que envia o evento de erro.
func ErrorCode(err error) string {
	return voiceErrorCode(err)
}

// Signaler é o conjunto de funções concretas injetado pelo main.go a partir
// do hub WebSocket (evita ciclo de import — webrtc não importa websocket).
type Signaler struct {
	// SendToUser envia em unicast a todas as conexões do usuário.
	SendToUser func(userID string, event any)
	// SendToClient envia em unicast a UMA conexão (clientID). Usado para o
	// signaling WebRTC (answer/ICE/erros), que pertence à conexão que originou
	// — não pode vazar para outras abas/dispositivos do mesmo usuário.
	SendToClient func(clientID string, event any)
	// ClientAnswers diz se a conexão ainda responde. Pode levar alguns segundos.
	// Nil: toda conexão registrada conta como viva.
	ClientAnswers func(clientID string) bool
	// BroadcastToUsers envia somente aos clientes cujo usuário está em allowed.
	BroadcastToUsers func(allowed map[string]bool, event any)
	// VoiceAudience retorna os usuários online autorizados a escutar os
	// eventos de voz do canal (permissão connect_voice, via
	// services.VoiceConnectors). Um canal que não existe mais não tem
	// audiência; um erro é temporário, e a sala tenta de novo.
	VoiceAudience func(channelID string) (map[string]bool, error)
}

// Manager é o SFU embutido: estado efêmero de salas de voz em memória
// (1 backend = 1 servidor). Salas são criadas sob demanda (get-or-create)
// e destruídas após um grace period vazias.
type Manager struct {
	cfg      *config.Config
	signaler Signaler

	api *webrtcAPI // MediaEngine/interceptors compartilhados (codec da sala)

	mu    sync.RWMutex
	rooms map[string]*Room
	// events guarda a fila de cada canal que já teve sala. Não encolhe: são poucos
	// bytes por canal de voz.
	events map[string]*eventQueue

	limiterMu sync.Mutex
	limiters  map[string]*userLimiters

	userMu    sync.Mutex
	userRooms map[string]map[string]struct{} // userID -> canalIDs (VOICE_MAX_ROOMS_PER_USER)

	ssrcMu    sync.Mutex
	ssrcOwner map[uint32]ssrcOwner // SSRC da track de áudio -> (sala, usuário)

	stopped atomic.Bool
}

// ssrcOwner associa o SSRC de uma track de áudio recebida ao peer que a
// publica (o interceptor de audio-level usa para reportar o nível à sala).
type ssrcOwner struct {
	peer *Peer
}

type userLimiters struct {
	signal    *rate.Limiter
	ice       *rate.Limiter
	subscribe *rate.Limiter
}

// Os candidates ICE têm uma cota própria: o cliente envia dezenas de uma vez a
// cada offer (um por interface, protocolo e servidor STUN/TURN) e, na cota da
// sinalização, essa rajada fazia recusar o mute e a saída que vinham depois. O
// burst padrão cabe na fila de renegociação do peer (64). VOICE_SIGNAL_RATE_*
// maiores que estes valem também aqui, e então é a fila que limita a rajada.
const (
	iceCandidateRate  = 20
	iceCandidateBurst = 60
)

// manager é o manager global (mesmo padrão do hub: websocket/hub.go).
// Nil até o main.go criar o manager; GetManager retorna nil nesse caso e os
// callers tratam (evento `error` genérico).
var manager *Manager

// NewManager cria o Manager global com a configuração e o Signaler do hub.
func NewManager(cfg *config.Config, s Signaler) *Manager {
	m := &Manager{
		cfg:       cfg,
		signaler:  s,
		rooms:     make(map[string]*Room),
		events:    make(map[string]*eventQueue),
		limiters:  make(map[string]*userLimiters),
		userRooms: make(map[string]map[string]struct{}),
		ssrcOwner: make(map[uint32]ssrcOwner),
	}
	api, err := newSharedAPI(cfg, m)
	if err != nil {
		// Codec inválido em VOICE_VIDEO_CODEC: o servidor não inicia
		// (mesma política de falha de configuração do boot).
		utils.Fatal("falha ao configurar o codec de vídeo de voz: " + err.Error())
	}
	m.api = api
	manager = m
	return m
}

// GetManager retorna o manager global (nil se o main.go ainda não o criou).
func GetManager() *Manager {
	return manager
}

// registerSSRC associa o SSRC de uma track de áudio recebida ao peer
// (chamado quando a track de áudio do peer é estabelecida).
//
// O registro é do manager inteiro, mas cada PeerConnection escolhe seus SSRCs
// sozinha: dois peers podem usar o mesmo valor. Nesse caso o último a
// registrar fica com o SSRC; o interceptor só conhece o SSRC e não tem como
// separar os dois.
func (m *Manager) registerSSRC(ssrc uint32, peer *Peer) {
	m.ssrcMu.Lock()
	m.ssrcOwner[ssrc] = ssrcOwner{peer: peer}
	m.ssrcMu.Unlock()
}

// unregisterSSRC remove o SSRC do registro (peer fechado ou track
// substituída), mas só se ele ainda for de peer. Antes, a remoção era só pelo
// SSRC: um peer saindo apagava o registro de outro que tivesse o mesmo SSRC,
// e o nível de áudio desse outro deixava de contar para o active speaker.
func (m *Manager) unregisterSSRC(ssrc uint32, peer *Peer) {
	if ssrc == 0 {
		return
	}
	m.ssrcMu.Lock()
	if m.ssrcOwner[ssrc].peer == peer {
		delete(m.ssrcOwner, ssrc)
	}
	m.ssrcMu.Unlock()
}

// reportAudioLevel encaminha o nível (dBFS) reportado pelo interceptor para a
// sala do SSRC (silencioso quando o SSRC não está registrado).
func (m *Manager) reportAudioLevel(ssrc uint32, level float64) {
	m.ssrcMu.Lock()
	o, ok := m.ssrcOwner[ssrc]
	m.ssrcMu.Unlock()

	if !ok {
		return
	}

	o.peer.room.noteAudioLevel(o.peer.userID, level)
}

// limiterFor retorna os token buckets do usuário (cria sob demanda).
func (m *Manager) limiterFor(userID string) *userLimiters {
	m.limiterMu.Lock()
	defer m.limiterMu.Unlock()
	l, ok := m.limiters[userID]
	if !ok {
		l = &userLimiters{
			signal: rate.NewLimiter(rate.Limit(m.cfg.VoiceSignalRateLimit), m.cfg.VoiceSignalRateBurst),
			ice: rate.NewLimiter(
				rate.Limit(max(iceCandidateRate, m.cfg.VoiceSignalRateLimit)),
				max(iceCandidateBurst, m.cfg.VoiceSignalRateBurst),
			),
			subscribe: rate.NewLimiter(rate.Limit(m.cfg.VoiceSubscribeRateLimit), m.cfg.VoiceSubscribeRateBurst),
		}
		m.limiters[userID] = l
	}
	return l
}

// checkSignal aplica o rate limit de sinalização do usuário.
func (m *Manager) checkSignal(userID string) error {
	if !m.limiterFor(userID).signal.Allow() {
		return ErrVoiceRateLimited
	}
	return nil
}

// checkSubscribe aplica o rate limit de subscribe do usuário.
func (m *Manager) checkSubscribe(userID string) error {
	if !m.limiterFor(userID).subscribe.Allow() {
		return ErrVoiceRateLimited
	}
	return nil
}

// getRoom retorna a sala do canal (nil quando não existe).
func (m *Manager) getRoom(channelID string) *Room {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rooms[channelID]
}

// createRoom cria e registra a sala (o caller já validou os limites).
func (m *Manager) createRoom(channelID string) *Room {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing := m.rooms[channelID]; existing != nil {
		return existing
	}
	events := m.events[channelID]
	if events == nil {
		events = &eventQueue{}
		m.events[channelID] = events
	}
	room := newRoom(m, channelID, events)
	m.rooms[channelID] = room
	return room
}

// removeRoom remove a sala do mapa (idempotente).
func (m *Manager) removeRoom(channelID string) *Room {
	m.mu.Lock()
	room := m.rooms[channelID]
	delete(m.rooms, channelID)
	m.mu.Unlock()
	return room
}

// trackUserRoom registra/limpa a sala do usuário para VOICE_MAX_ROOMS_PER_USER.
func (m *Manager) trackUserRoom(userID, channelID string, add bool) {
	m.userMu.Lock()
	defer m.userMu.Unlock()
	if add {
		set := m.userRooms[userID]
		if set == nil {
			set = make(map[string]struct{})
			m.userRooms[userID] = set
		}
		set[channelID] = struct{}{}
		return
	}
	if set := m.userRooms[userID]; set != nil {
		delete(set, channelID)
		if len(set) == 0 {
			delete(m.userRooms, userID)
		}
	}
}

// userRoomCount retorna quantas salas distintas o usuário ocupa.
func (m *Manager) userRoomCount(userID string) int {
	m.userMu.Lock()
	defer m.userMu.Unlock()
	return len(m.userRooms[userID])
}

// Join adiciona o usuário à sala de voz do canal (cria o peer sem PC; a
// PeerConnection só existe após o voice_offer). Enforce de VOICE_MAX_ROOM_PEERS
// e VOICE_MAX_ROOMS_PER_USER. A permissão de canal (connect_voice) é checada
// antes, no websocket/client.go. clientID identifica a conexão que pediu o
// join (o voice_joined vai só para ela, não para todas as conexões do usuário).
func (m *Manager) Join(channelID, userID, clientID string, want ReceiveSlotsRequest) error {
	if m.stopped.Load() {
		return ErrVoiceRoomClosed
	}
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	err := m.reserveUserRoom(userID, channelID)
	if errors.Is(err, ErrVoiceAlreadyInRoom) && m.removeDeadSessions(userID, clientID) {
		err = m.reserveUserRoom(userID, channelID)
	}
	if err != nil {
		return err
	}

	for {
		if m.stopped.Load() {
			m.trackUserRoom(userID, channelID, false)
			return ErrVoiceRoomClosed
		}
		room := m.getRoom(channelID)
		if room == nil {
			room = m.createRoom(channelID)
		}
		err := room.addPeer(userID, clientID, want)
		if errors.Is(err, ErrVoiceRoomClosed) {
			// O cleanup venceu a corrida e já removeu a Room do manager.
			continue
		}
		if err != nil {
			m.trackUserRoom(userID, channelID, false)
			return err
		}
		return nil
	}
}

// removeDeadSessions tira da call as entradas do usuário cuja conexão não responde
// mais e diz se tirou alguma. Quem troca de rede volta por outra conexão enquanto a
// antiga ainda parece aberta, e ficaria sem entrar até o ICE dela falhar, uns 30 s
// depois. Uma conexão que responde é outro aparelho em uso: ela fica.
func (m *Manager) removeDeadSessions(userID, clientID string) bool {
	if m.signaler.ClientAnswers == nil {
		return false
	}
	removed := false
	for _, channelID := range m.UserVoiceChannels(userID) {
		room := m.getRoom(channelID)
		if room == nil {
			continue
		}
		peer := room.peer(userID)
		if peer == nil {
			continue
		}
		if owner := peer.ownerClientID(); owner == clientID || m.signaler.ClientAnswers(owner) {
			continue
		}
		room.removePeer(peer)
		removed = true
	}
	return removed
}

func (m *Manager) clientPeer(channelID, userID, clientID string) (*Room, *Peer, error) {
	room := m.getRoom(channelID)
	if room == nil {
		return nil, nil, ErrVoiceNotFound
	}
	peer := room.peer(userID)
	if peer == nil || !peer.ownsClient(clientID) {
		return nil, nil, ErrVoiceNotFound
	}
	return room, peer, nil
}

// Leave remove o usuário da sala de voz do canal (saída explícita). Não passa
// pelo rate limit: recusada, a saída deixaria o usuário na call, e o que se
// repete é só a entrada, que já é limitada.
func (m *Manager) Leave(channelID, userID, clientID string) error {
	room, peer, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	room.removePeer(peer)
	return nil
}

func (m *Manager) reserveUserRoom(userID, channelID string) error {
	m.userMu.Lock()
	defer m.userMu.Unlock()

	set := m.userRooms[userID]
	if set == nil {
		set = make(map[string]struct{})
		m.userRooms[userID] = set
	}
	if _, ok := set[channelID]; ok {
		return ErrVoiceAlreadyInRoom
	}
	if len(set) >= m.cfg.VoiceMaxRoomsPerUser {
		return ErrVoiceAlreadyInRoom
	}
	set[channelID] = struct{}{}
	return nil
}

// UserVoiceChannels retorna os canais de voz em que o usuário possui
// peer ativo, em ordem determinística.
func (m *Manager) UserVoiceChannels(userID string) []string {
	m.userMu.Lock()
	defer m.userMu.Unlock()
	channels := make([]string, 0, len(m.userRooms[userID]))
	for channelID := range m.userRooms[userID] {
		channels = append(channels, channelID)
	}
	sort.Strings(channels)
	return channels
}

func (m *Manager) ClientOffline(userID, clientID string) {
	m.userMu.Lock()
	channelIDs := make([]string, 0, len(m.userRooms[userID]))
	for id := range m.userRooms[userID] {
		channelIDs = append(channelIDs, id)
	}
	m.userMu.Unlock()

	for _, channelID := range channelIDs {
		room := m.getRoom(channelID)
		if room == nil {
			continue
		}
		peer := room.peer(userID)
		if peer != nil && peer.ownsClient(clientID) {
			room.removePeer(peer)
		}
	}
}

// ClientOffer processa a oferta SDP do cliente (join, screen share ou mais
// slots) e responde com voice_answer + trickle ICE. clientID é a conexão que
// enviou a oferta: ela passa a ser a "dono" do signaling da PeerConnection
// (voice_answer/ICE/erros vão só para ela).
func (m *Manager) ClientOffer(channelID, userID, clientID, sdp string) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}

	_, peer, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}

	if err := validateSDP(sdp, m.cfg, true); err != nil {
		return err
	}

	// Antes de enfileirar: os candidates chegam logo atrás do offer.
	peer.noteOfferICE(redundantICELines(sdp))

	cameraOn, screenOn := peer.mediaIntent()

	return peer.enqueue(func() error {
		return refusedSDP(peer.handleOffer(
			clientID,
			sdp,
			cameraOn,
			screenOn,
		))
	})
}

// refusedSDP dá o código voice-invalid-sdp a uma SDP que passou na validação e o
// pion recusou. Sem código, o erro chegava como voice-not-found, que os clientes
// ignoram, e quem mandou o offer esperava uma resposta que não vinha.
func refusedSDP(err error) error {
	if err == nil || voiceErrorCode(err) != "" {
		return err
	}
	utils.Warnf("webrtc: SDP recusada: %v", err)
	return ErrVoiceInvalidSDP
}

// ClientAnswer processa a resposta SDP do cliente a uma renegociação
// iniciada pelo servidor.
func (m *Manager) ClientAnswer(channelID, userID, clientID, sdp string) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	_, peer, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if err := validateSDP(sdp, m.cfg, false); err != nil {
		return err
	}
	return peer.enqueue(func() error { return refusedSDP(peer.handleAnswer(sdp)) })
}

// AddICECandidate entrega um candidate trickle de ICE do cliente.
func (m *Manager) AddICECandidate(channelID, userID, clientID, candidate, sdpMid string, sdpMLineIndex int) error {
	if err := validateCandidate(candidate); err != nil {
		return err
	}
	_, peer, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if peer.ignoresICE(sdpMid, sdpMLineIndex) {
		return nil
	}
	if !m.limiterFor(userID).ice.Allow() {
		return ErrVoiceRateLimited
	}
	return peer.enqueue(func() error {
		return peer.addICECandidate(candidate, sdpMid, sdpMLineIndex)
	})
}

// Subscribe faz o subscriber começar a receber uma track explícita do
// publisher: vídeo/screen em um slot de vídeo (vídeo sempre explícito, D5) ou
// o áudio da transmissão (screen_audio) em um slot de áudio de tela. As
// assinaturas de screen e screen_audio são independentes.
func (m *Manager) Subscribe(
	channelID,
	subscriberID,
	clientID,
	publisherID,
	kind string,
) error {
	if err := m.checkSubscribe(subscriberID); err != nil {
		return err
	}

	if !subscribableKind(kind) {
		return ErrVoiceInvalidSDP
	}

	// Valida que ESTA conexão WebSocket é dona do subscriber.
	room, sub, err := m.clientPeer(channelID, subscriberID, clientID)
	if err != nil {
		return err
	}

	// Publisher é apenas o alvo da assinatura.
	pub := room.peer(publisherID)
	if pub == nil {
		return ErrVoiceNotFound
	}

	if sub == pub {
		return ErrVoiceNotFound
	}

	if !pub.hasActiveTrack(kind) {
		return ErrVoiceNotFound
	}

	return sub.subscribeTrack(pub, kind)
}

// subscribableKind indica os kinds aceitos em track_subscribe/unsubscribe.
func subscribableKind(kind string) bool {
	return kind == "video" || kind == "screen" || kind == "screen_audio"
}

// Unsubscribe para de forwardar a track (video/screen/screen_audio) do
// publisher para o subscriber (o slot fica vazio, sem renegociação).
func (m *Manager) Unsubscribe(
	channelID,
	subscriberID,
	clientID,
	publisherID,
	kind string,
) error {
	if err := m.checkSubscribe(subscriberID); err != nil {
		return err
	}

	_, sub, err := m.clientPeer(channelID, subscriberID, clientID)
	if err != nil {
		return err
	}

	if !subscribableKind(kind) {
		return ErrVoiceInvalidSDP
	}

	sub.releaseSlot(publisherID, kind)
	return nil
}

// SetMuted atualiza o estado do mic do usuário e notifica os leitores do
// canal (o cliente para de enviar frames; os slots param de receber pacotes).
func (m *Manager) SetMuted(channelID, userID, clientID string, muted bool) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	room, _, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if room == nil || !room.hasPeer(userID) {
		return ErrVoiceNotFound
	}
	room.setMuted(userID, muted)
	return nil
}

// SetCameraOn atualiza o estado da câmera do usuário e notifica os leitores
// do canal (o cliente para de enviar frames; idem mic).
func (m *Manager) SetCameraOn(channelID, userID, clientID string, on bool) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	room, _, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if room == nil || !room.hasPeer(userID) {
		return ErrVoiceNotFound
	}
	room.setCameraOn(userID, on)
	return nil
}

// StartScreenShare atualiza o estado de screen share do usuário e notifica
// os leitores do canal. A track nova chega na renegociação seguinte
// (voice_offer com a m-line de vídeo adicional).
func (m *Manager) StartScreenShare(channelID, userID, clientID string) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	room, _, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if room == nil || !room.hasPeer(userID) {
		return ErrVoiceNotFound
	}
	room.setScreenSharing(userID, true)
	return nil
}

// StopScreenShare remove o estado de screen share do usuário (a track é
// removida na renegociação seguinte).
func (m *Manager) StopScreenShare(channelID, userID, clientID string) error {
	if err := m.checkSignal(userID); err != nil {
		return err
	}
	room, _, err := m.clientPeer(channelID, userID, clientID)
	if err != nil {
		return err
	}
	if room == nil || !room.hasPeer(userID) {
		return ErrVoiceNotFound
	}
	room.setScreenSharing(userID, false)
	return nil
}

// UserOffline remove o peer do usuário de todas as salas (a última conexão
// WebSocket dele caiu — gancho do hub). Chamado pelo hub.
func (m *Manager) UserOffline(userID string) {
	m.userMu.Lock()
	channelIDs := make([]string, 0, len(m.userRooms[userID]))
	for id := range m.userRooms[userID] {
		channelIDs = append(channelIDs, id)
	}
	m.userMu.Unlock()

	for _, channelID := range channelIDs {
		room := m.getRoom(channelID)
		if room == nil {
			continue
		}

		peer := room.peer(userID)
		if peer == nil {
			continue
		}

		// removePeer também limpa userRooms.
		room.removePeer(peer)
	}
	m.limiterMu.Lock()
	delete(m.limiters, userID)
	m.limiterMu.Unlock()
}

// RecheckAccess tira das calls quem perdeu connect_voice. Chame depois de mudar
// permissões: do canal, ou de todos com channelID vazio. Não espera a checagem.
func (m *Manager) RecheckAccess(channelID string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for id, room := range m.rooms {
		if channelID == "" || id == channelID {
			room.recheckAccess()
		}
	}
}

// DestroyRoom destrói a sala de voz do canal (canal de voz excluído): fecha
// todas as PeerConnections e notifica os membros (error voice-room-closed +
// voice_leave). Chamado por services.DeleteChannel.
func (m *Manager) DestroyRoom(channelID string) {
	room := m.removeRoom(channelID)
	if room == nil {
		return
	}
	room.destroyWithClosedNotice()
}

// Shutdown fecha todas as PeerConnections e para o manager (encerramento da
// aplicação). Chamado pelo main.go após o hub.Shutdown.
func (m *Manager) Shutdown() {
	if !m.stopped.CompareAndSwap(false, true) {
		return
	}
	m.mu.Lock()
	rooms := make([]*Room, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.rooms = make(map[string]*Room)
	m.mu.Unlock()

	for _, room := range rooms {
		room.destroy()
	}

	// Encerra o ICEUDPMux (libera a porta UDP compartilhada).
	if m.api != nil && m.api.iceMux != nil {
		_ = m.api.iceMux.Close()
	}
}

// GracePeriod retorna o grace period de destruição de salas vazias (D11).
func (m *Manager) GracePeriod() time.Duration {
	if m.cfg.VoiceRoomCleanupGrace > 0 {
		return m.cfg.VoiceRoomCleanupGrace
	}
	return 30 * time.Second
}
