package webrtc

import (
	"sort"
	"sync"
	"time"

	"papo/internal/models"
	"papo/internal/utils"

	"github.com/pion/webrtc/v4"
)

// Parâmetros do active speaker (D8): decaimento do score por tick (1s) e
// threshold mínimo de nível (dBFS) para permanecer no top-K. Score é o
// nível mais alto visto na janela (RFC 6464, dBFS = -level).
const (
	scoreDecayPerTick = 15.0
	scoreThreshold    = -95.0
	activeSpeakerTick = time.Second

	// Um candidato precisa estar pelo menos 6 dB acima
	// para substituir alguém que já possui slot.
	audioSwitchMarginDB = 6.0

	// Consideramos atividade recente por 300ms.
	audioActivityWindow = 300 * time.Millisecond

	// Depois que a atividade para, preserva o slot por mais 1.5s.
	audioHangover = 1500 * time.Millisecond

	// Somente usado para detectar atividade/hangover.
	// NÃO corta nem bloqueia áudio abaixo desse valor.
	audioActivityThreshold = -60.0
)

// Room é uma sala de voz efêmera em memória: peers (1 por usuário — D10),
// scores de active speaker (D8) e o grace period de destruição (D11).
type Room struct {
	m         *Manager
	channelID string

	mu     sync.Mutex
	peers  map[string]*Peer
	closed bool

	// active speakers (D8): score por usuário + top-K da sala (p/ broadcast).
	scores   map[string]float64
	lastTopK []string

	// Último momento em que o usuário teve áudio significativo.
	lastAudioActivity map[string]time.Time

	// Numera os cálculos de roteamento de áudio (ver audioSyncsLocked).
	audioRevision uint64

	tickerStop chan struct{}
	cleanup    *time.Timer
}

func newRoom(m *Manager, channelID string) *Room {
	r := &Room{
		m:                 m,
		channelID:         channelID,
		peers:             make(map[string]*Peer),
		scores:            make(map[string]float64),
		lastAudioActivity: make(map[string]time.Time),
		tickerStop:        make(chan struct{}),
	}
	go r.ticker()
	return r
}

type scoredCandidate struct {
	id    string
	score float64
}

type audioPeerView struct {
	peer    *Peer
	muted   bool
	track   *webrtc.TrackRemote
	current []string
	slots   int // quantos microfones ele recebe ao mesmo tempo
}

func (r *Room) stableSelectLocked(
	candidates []scoredCandidate,
	current []string,
	now time.Time,
	k int,
) []string {
	if k <= 0 || len(candidates) == 0 {
		return nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}

		return candidates[i].id < candidates[j].id
	})

	scoreByID := make(map[string]float64, len(candidates))

	for _, c := range candidates {
		scoreByID[c.id] = c.score
	}

	selected := make([]string, 0, k)
	selectedSet := make(map[string]struct{}, k)

	// Primeiro preserva quem já estava selecionado.
	for _, id := range current {
		if len(selected) == k {
			break
		}

		if _, valid := scoreByID[id]; !valid {
			continue
		}

		if _, duplicate := selectedSet[id]; duplicate {
			continue
		}

		selected = append(selected, id)
		selectedSet[id] = struct{}{}
	}

	// Preenche slots vazios pelos melhores candidatos.
	for _, c := range candidates {
		if len(selected) == k {
			break
		}

		if _, exists := selectedSet[c.id]; exists {
			continue
		}

		selected = append(selected, c.id)
		selectedSet[c.id] = struct{}{}
	}

	// Challengers precisam vencer o incumbent por 6 dB.
	for _, challenger := range candidates {
		if _, selectedAlready := selectedSet[challenger.id]; selectedAlready {
			continue
		}

		// Hangover protege quem já estava selecionado.
		// Não permite que áudio antigo promova um challenger.
		last, active := r.lastAudioActivity[challenger.id]
		if !active || now.Sub(last) > audioActivityWindow {
			continue
		}

		weakestIdx := -1
		weakestScore := 0.0

		for i, incumbent := range selected {
			// Protege durante o hangover.
			if last, ok := r.lastAudioActivity[incumbent]; ok {
				age := now.Sub(last)

				inHangover :=
					age > audioActivityWindow &&
						age <= audioActivityWindow+audioHangover

				if inHangover {
					continue
				}
			}

			score := scoreByID[incumbent]

			if weakestIdx == -1 ||
				score < weakestScore ||
				(score == weakestScore &&
					incumbent > selected[weakestIdx]) {

				weakestIdx = i
				weakestScore = score
			}
		}

		// Todos os incumbents estão protegidos.
		if weakestIdx == -1 {
			continue
		}

		if challenger.score < weakestScore+audioSwitchMarginDB {
			// Os próximos têm score <= challenger.
			break
		}

		old := selected[weakestIdx]

		delete(selectedSet, old)

		selected[weakestIdx] = challenger.id
		selectedSet[challenger.id] = struct{}{}
	}

	// Importante: NÃO ordenar novamente.
	//
	// Isso mantém a posição dos active-speakers estável também,
	// evitando broadcasts só porque dois incumbents inverteram 1 dB.
	return selected
}

func (r *Room) audioViewsLocked() map[string]audioPeerView {
	views := make(map[string]audioPeerView, len(r.peers))

	for id, p := range r.peers {
		if p == nil {
			continue
		}

		muted, track, current, slots := p.audioRoutingSnapshot()

		views[id] = audioPeerView{
			peer:    p,
			muted:   muted,
			track:   track,
			current: current,
			slots:   slots,
		}
	}

	return views
}

func resolveAudioFromViews(
	set []string,
	views map[string]audioPeerView,
) ([]*Peer, []*webrtc.TrackRemote) {
	owners := make([]*Peer, len(set))
	tracks := make([]*webrtc.TrackRemote, len(set))

	for i, id := range set {
		view, ok := views[id]
		if !ok {
			continue
		}

		owners[i] = view.peer
		tracks[i] = view.track
	}

	return owners, tracks
}

func (r *Room) activeSpeakerCandidatesLocked(
	views map[string]audioPeerView,
	now time.Time,
) []scoredCandidate {
	candidates := make([]scoredCandidate, 0, len(r.scores))

	incumbents := make(map[string]struct{}, len(r.lastTopK))
	for _, id := range r.lastTopK {
		incumbents[id] = struct{}{}
	}

	for id, score := range r.scores {
		view, exists := views[id]
		if !exists || view.muted || view.track == nil {
			continue
		}

		if score < scoreThreshold {
			continue
		}

		last, ok := r.lastAudioActivity[id]
		if !ok {
			continue
		}

		age := now.Sub(last)

		if _, incumbent := incumbents[id]; incumbent {
			// Quem já está selecionado recebe hangover.
			if age > audioActivityWindow+audioHangover {
				continue
			}
		} else {
			// Quem NÃO está selecionado precisa estar falando agora.
			if age > audioActivityWindow {
				continue
			}
		}

		candidates = append(candidates, scoredCandidate{
			id:    id,
			score: score,
		})
	}

	return candidates
}

// ticker decaia os scores e sincroniza os slots de áudio dos subscribers a
// cada segundo (D8). Roda em goroutine própria por sala.
func (r *Room) ticker() {
	t := time.NewTicker(activeSpeakerTick)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			r.tick()
		case <-r.tickerStop:
			return
		}
	}
}

// tick decaia os scores, recalcula o top-K da sala e o top-K de cada
// subscriber (excluindo si mesmo) e sincroniza os slots de áudio.
func (r *Room) tick() {
	r.mu.Lock()

	if r.closed {
		r.mu.Unlock()
		return
	}

	now := time.Now()

	// Um snapshot de cada Peer por tick.
	views := r.audioViewsLocked()

	// ActiveSpeakerUpdate também usa hysteresis + hangover.
	roomTopK := r.stableSelectLocked(
		r.activeSpeakerCandidatesLocked(views, now),
		r.lastTopK,
		now,
		r.m.cfg.VoiceAudioSlots,
	)

	syncs := r.audioSyncsLocked(views, now)

	topKChanged := !sameStringSlice(roomTopK, r.lastTopK)

	if topKChanged {
		r.lastTopK = roomTopK
	}

	// Decay vale para o próximo tick.
	for id, score := range r.scores {
		score -= scoreDecayPerTick

		if score < scoreThreshold {
			delete(r.scores, id)
		} else {
			r.scores[id] = score
		}
	}

	r.mu.Unlock()

	for _, s := range syncs {
		s.apply()
	}
	for _, view := range views {
		view.peer.measuredLink().tick(now)
	}

	if topKChanged {
		r.m.broadcastVoice(r.channelID, ActiveSpeakerUpdate{
			Type:      EventTypeActiveSpeakerUpdate,
			ChannelID: r.channelID,
			UserIDs:   roomTopK,
		})
	}
}

// audioSync é o áudio que um subscriber deve receber.
type audioSync struct {
	peer     *Peer
	revision uint64
	set      []string
	owners   []*Peer
	tracks   []*webrtc.TrackRemote
}

func (s audioSync) apply() {
	s.peer.setAudioSet(s.revision, s.set, s.owners, s.tracks)
}

// audioSyncsLocked calcula o áudio de cada subscriber (excluindo ele mesmo). O
// resultado é aplicado sem r.mu, e dois cálculos podem ser aplicados fora de
// ordem: a revisão deixa valer o mais novo. O caller segura r.mu.
func (r *Room) audioSyncsLocked(views map[string]audioPeerView, now time.Time) []audioSync {
	r.audioRevision++
	syncs := make([]audioSync, 0, len(views))
	for id, view := range views {
		set := r.audioSetLocked(id, view.current, view.slots, now, views)
		owners, tracks := resolveAudioFromViews(set, views)
		syncs = append(syncs, audioSync{
			peer:     view.peer,
			revision: r.audioRevision,
			set:      set,
			owners:   owners,
			tracks:   tracks,
		})
	}
	return syncs
}

// syncAudio roteia o áudio na hora, sem esperar o próximo tick: quem desmuta,
// começa a enviar o microfone ou acaba de receber os slots perderia até um
// segundo de voz.
func (r *Room) syncAudio() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	syncs := r.audioSyncsLocked(r.audioViewsLocked(), time.Now())
	r.mu.Unlock()

	for _, s := range syncs {
		s.apply()
	}
}

// audioSetLocked retorna os publishers que devem ser encaminhados para um
// subscriber.
//
// Se todos os publishers couberem nos slots, todos são encaminhados,
// independentemente do nível de áudio.
//
// Quando há mais publishers que slots, o audio-level é usado apenas para
// priorizar quem ocupa os slots.
//
// Deve ser chamado com r.mu segurado.
func (r *Room) audioSetLocked(
	excludeID string,
	current []string,
	k int,
	now time.Time,
	views map[string]audioPeerView,
) []string {
	candidates := make([]scoredCandidate, 0, len(views))

	for id, view := range views {
		if id == excludeID {
			continue
		}

		if view.muted || view.track == nil {
			continue
		}

		// Quem não tem audio-level continua elegível,
		// mas perde prioridade se houver competição.
		score := -1000.0

		if s, ok := r.scores[id]; ok {
			score = s
		}

		candidates = append(candidates, scoredCandidate{
			id:    id,
			score: score,
		})
	}

	return r.stableSelectLocked(
		candidates,
		current,
		now,
		k,
	)
}

// noteAudioLevel registra o nível (dBFS) de um usuário no score da sala
// (chamado pelo interceptor de audio-level — active_speaker.go).
func (r *Room) noteAudioLevel(userID string, level float64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return
	}

	p := r.peers[userID]
	if p == nil || p.isMuted() {
		return
	}

	if level >= audioActivityThreshold {
		r.lastAudioActivity[userID] = time.Now()
	}

	if cur, ok := r.scores[userID]; !ok || level > cur {
		r.scores[userID] = level
	}
}

func (r *Room) rebindPublishedTrack(pub *Peer, kind string, track *webrtc.TrackRemote) {
	r.mu.Lock()
	subs := make([]*Peer, 0, len(r.peers))
	for _, sub := range r.peers {
		if sub != pub {
			subs = append(subs, sub)
		}
	}
	r.mu.Unlock()

	for _, sub := range subs {
		sub.rebindSlot(pub, kind, track)
	}
}

// addPeer adiciona o usuário à sala (cria o peer sem PC — a PeerConnection
// só existe após o voice_offer). Enforce de VOICE_MAX_ROOM_PEERS. clientID é a
// conexão que pediu o join (o voice_joined vai só para ela).
func (r *Room) addPeer(userID, clientID string, want ReceiveSlotsRequest) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrVoiceRoomClosed
	}
	if _, ok := r.peers[userID]; ok {
		r.mu.Unlock()
		return ErrVoiceAlreadyInRoom
	}
	if len(r.peers) >= r.m.cfg.VoiceMaxRoomPeers {
		r.mu.Unlock()
		return ErrVoiceRoomFull
	}

	peer := newPeer(r.m, r, userID, clientID)
	peer.receiveSlots = grantReceiveSlots(r.m.cfg, want)
	r.peers[userID] = peer
	r.mu.Unlock()

	r.cancelCleanup()

	// Estado inicial ao late joiner (unicast à conexão que pediu o join) +
	// notifica os demais leitores.
	members := r.members()
	if r.m.signaler.SendToClient != nil {
		r.m.signaler.SendToClient(clientID, VoiceJoined{
			Type:           EventTypeVoiceJoined,
			ChannelID:      r.channelID,
			PeerID:         peer.id,
			VideoCodec:     r.m.cfg.VoiceVideoCodec,
			Members:        members,
			ActiveSpeakers: r.currentTopK(),
			ReceiveSlots:   peer.receiveSlots,
		})
	}
	r.m.broadcastVoice(r.channelID, VoiceStateUpdate{
		Type:          EventTypeVoiceStateUpdate,
		ChannelID:     r.channelID,
		UserID:        userID,
		Muted:         true,
		CameraOn:      false,
		ScreenSharing: false,
	})
	return nil
}

// removePeer remove o usuário da sala: libera os slots que ele ocupava nos
// demais subscribers (vídeo + áudio), fecha a PeerConnection e notifica os
// leitores (voice_leave). Se a sala fica vazia, agenda a destruição (D11).
func (r *Room) removePeer(peer *Peer) {
	if peer == nil {
		return
	}

	r.mu.Lock()

	current := r.peers[peer.userID]

	if current != peer {
		r.mu.Unlock()
		return
	}

	delete(r.peers, peer.userID)
	delete(r.scores, peer.userID)
	delete(r.lastAudioActivity, peer.userID)
	if len(r.peers) == 0 {
		r.scheduleCleanupLocked()
	}
	syncs := r.audioSyncsLocked(r.audioViewsLocked(), time.Now())
	r.mu.Unlock()

	// Limpa o tracking de salas do usuário (VOICE_MAX_ROOMS_PER_USER). É aqui
	// — e não nos callers (Leave/UserOffline) — porque removePeer é o único
	// ponto por onde um peer sai da sala (saída explícita, WS offline, falha
	// de ICE/PC). Sem isso, uma falha de PC deixa entry stale em userRooms e
	// o usuário não consegue reentrar (ErrVoiceAlreadyInRoom).
	r.m.trackUserRoom(peer.userID, r.channelID, false)

	// Libera os slots de vídeo que o peer publicava nos demais subscribers e
	// resincroniza o áudio (o top-K já não inclui o peer que saiu).
	for _, s := range syncs {
		s.peer.releaseAllFrom(peer)
		s.apply()
	}
	ownerClient := peer.ownerClientID()
	peer.close()

	r.broadcastLeave(r.m.audience(r.channelID), peer, ownerClient)
}

// broadcastLeave distribui o voice_leave do peer à audiência do canal e
// garante que ele chegue também à conexão que estava na call (ownerClient).
//
// A audiência é quem tem connect_voice agora. Se o usuário perdeu essa
// permissão durante a call e então sai (ou é removido), ele não está nela e
// nunca recebia o próprio voice_leave: o cliente ficava esperando a
// confirmação da saída até desistir por timeout. A conexão dona recebe o
// evento em unicast nesse caso; quem continua na audiência recebe pelo
// broadcast, sem duplicar.
func (r *Room) broadcastLeave(allowed map[string]bool, peer *Peer, ownerClient string) {
	leave := VoiceLeave{
		Type:      EventTypeVoiceLeave,
		ChannelID: r.channelID,
		UserID:    peer.userID,
		PeerID:    peer.id,
	}
	r.m.broadcastTo(allowed, leave)
	if !allowed[peer.userID] && ownerClient != "" && r.m.signaler.SendToClient != nil {
		r.m.signaler.SendToClient(ownerClient, leave)
	}
}

func (r *Room) releasePublishedKind(pub *Peer, kind string) {
	r.mu.Lock()

	subs := make([]*Peer, 0, len(r.peers))
	for _, sub := range r.peers {
		if sub != pub {
			subs = append(subs, sub)
		}
	}

	r.mu.Unlock()

	for _, sub := range subs {
		sub.releaseFrom(pub, kind)
	}
}

// hasPeer indica se o usuário está na sala.
func (r *Room) hasPeer(userID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.peers[userID]
	return ok
}

// peer retorna o peer do usuário (nil quando não está na sala).
func (r *Room) peer(userID string) *Peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peers[userID]
}

// peerCount retorna a quantidade de peers na sala.
func (r *Room) peerCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.peers)
}

// members retorna o estado de voz dos membros (p/ voice_joined e logs).
func (r *Room) members() []models.VoiceState {
	r.mu.Lock()
	defer r.mu.Unlock()
	states := make([]models.VoiceState, 0, len(r.peers))
	for _, p := range r.peers {
		states = append(states, p.state())
	}
	sort.Slice(states, func(i, j int) bool { return states[i].UserID < states[j].UserID })
	return states
}

// currentTopK retorna o top-K atual da sala (para o voice_joined).
func (r *Room) currentTopK() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]string, 0, len(r.lastTopK))

	for _, id := range r.lastTopK {
		if _, exists := r.peers[id]; !exists {
			continue
		}

		if _, hasScore := r.scores[id]; !hasScore {
			continue
		}

		out = append(out, id)
	}

	return out
}

// setMuted atualiza o estado do mic e notifica os leitores do canal.
func (r *Room) setMuted(userID string, muted bool) {
	peer := r.peer(userID)
	if peer == nil {
		return
	}

	state := peer.updateState(&muted, nil, nil)

	var (
		activeSpeakersChanged bool
		activeSpeakers        []string
	)

	if muted {
		r.mu.Lock()

		delete(r.scores, userID)
		delete(r.lastAudioActivity, userID)

		if len(r.lastTopK) > 0 {
			next := make([]string, 0, len(r.lastTopK))
			for _, id := range r.lastTopK {
				if id == userID {
					activeSpeakersChanged = true
					continue
				}
				next = append(next, id)
			}

			if activeSpeakersChanged {
				r.lastTopK = next
				activeSpeakers = append([]string{}, next...)
			}
		}

		r.mu.Unlock()
	} else {
		// Antes do broadcast, que consulta o banco para achar a audiência.
		r.syncAudio()
	}

	r.broadcastState(state)

	if activeSpeakersChanged {
		r.m.broadcastVoice(r.channelID, ActiveSpeakerUpdate{
			Type:      EventTypeActiveSpeakerUpdate,
			ChannelID: r.channelID,
			UserIDs:   activeSpeakers,
		})
	}
}

// setCameraOn registra apenas a intenção de câmera. O estado camera_on só é
// publicado por setPublishedKind quando a TrackRemote já existe no SFU.
func (r *Room) setCameraOn(userID string, on bool) {
	peer := r.peer(userID)
	if peer == nil {
		return
	}
	peer.updateMediaIntent(&on, nil)
}

// setScreenSharing registra apenas a intenção. screen_sharing=true só é
// publicado quando a TrackRemote da tela efetivamente chegou ao SFU.
func (r *Room) setScreenSharing(userID string, on bool) {
	peer := r.peer(userID)
	if peer == nil {
		return
	}
	peer.updateMediaIntent(nil, &on)
}

func (r *Room) setPublishedKind(peer *Peer, kind string, on bool) {
	if peer == nil {
		return
	}

	var (
		state   models.VoiceState
		changed bool
	)

	switch kind {
	case "video":
		state, changed = peer.updatePublishedMedia(&on, nil, nil)
	case "screen":
		state, changed = peer.updatePublishedMedia(nil, &on, nil)
	case "screen_audio":
		state, changed = peer.updatePublishedMedia(nil, nil, &on)
	default:
		return
	}

	if changed {
		r.broadcastState(state)
	}
}

// broadcastState distribui o estado de voz de um usuário aos leitores do
// canal de voz.
func (r *Room) broadcastState(state models.VoiceState) {
	r.m.broadcastVoice(r.channelID, VoiceStateUpdate{
		Type:          EventTypeVoiceStateUpdate,
		ChannelID:     r.channelID,
		UserID:        state.UserID,
		Muted:         state.Muted,
		CameraOn:      state.CameraOn,
		ScreenSharing: state.ScreenSharing,
		ScreenAudio:   state.ScreenAudio,
	})
}

// destroy encerra a sala (fecha as PCs, para o ticker e o grace period) sem
// notificar — usado quando a sala está vazia ou no shutdown.
func (r *Room) destroy() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.cleanup != nil {
		r.cleanup.Stop()
		r.cleanup = nil
	}
	close(r.tickerStop)
	peers := make([]*Peer, 0, len(r.peers))
	for _, p := range r.peers {
		peers = append(peers, p)
	}
	r.peers = make(map[string]*Peer)
	r.mu.Unlock()

	for _, p := range peers {
		r.m.trackUserRoom(p.userID, r.channelID, false)
		p.close()
	}
}

// destroyWithClosedNotice encerra a sala notificaando os membros (error
// voice-room-closed + voice_leave) — usado quando o canal de voz é excluído.
func (r *Room) destroyWithClosedNotice() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.cleanup != nil {
		r.cleanup.Stop()
		r.cleanup = nil
	}
	close(r.tickerStop)
	peers := make([]*Peer, 0, len(r.peers))
	for _, p := range r.peers {
		peers = append(peers, p)
	}
	r.peers = make(map[string]*Peer)
	r.mu.Unlock()

	allowed := r.m.audience(r.channelID)
	for _, p := range peers {
		// Vai a todas as conexões do usuário, então leva o canal: sem ele, um
		// cliente em call em outro canal não sabia se o aviso era da call dele.
		r.m.signaler.SendToUser(p.userID, VoiceError{
			Type:      "error",
			Message:   "sala de voz encerrada",
			Code:      CodeVoiceRoomClosed,
			ChannelID: r.channelID,
		})
		ownerClient := p.ownerClientID()
		r.broadcastLeave(allowed, p, ownerClient)
		r.m.trackUserRoom(p.userID, r.channelID, false)
		p.close()
	}
}

// scheduleCleanup agenda a destruição da sala vazia após o grace period
// (D11). Chamado com r.mu segurado.
func (r *Room) scheduleCleanupLocked() {
	if r.cleanup != nil {
		r.cleanup.Stop()
	}
	grace := r.m.GracePeriod()
	r.cleanup = time.AfterFunc(grace, func() {
		// Ordem de locks: manager -> room. Join nunca segura ambos ao mesmo tempo.
		r.m.mu.Lock()
		r.mu.Lock()

		if cur := r.m.rooms[r.channelID]; cur != r || r.closed || len(r.peers) != 0 {
			r.mu.Unlock()
			r.m.mu.Unlock()
			return
		}

		// Verificação + fechamento + remoção precisam ser uma única transição.
		r.closed = true
		r.cleanup = nil
		close(r.tickerStop)
		delete(r.m.rooms, r.channelID)

		r.mu.Unlock()
		r.m.mu.Unlock()
		utils.Infof("webrtc: sala de voz %s destruída (vazia após %s)", r.channelID, grace)
	})
}

// cancelCleanup cancela a destruição agendada (novo join).
func (r *Room) cancelCleanup() {
	r.mu.Lock()
	if r.cleanup != nil {
		r.cleanup.Stop()
		r.cleanup = nil
	}
	r.mu.Unlock()
}

// sameStringSlice compara duas slices de strings por conteúdo e ordem.
func sameStringSlice(a, b []string) bool {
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
