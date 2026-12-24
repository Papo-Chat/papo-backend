package webrtc

import (
	"sync"
	"time"

	"papo/internal/utils"
)

// Eventos de voz de uma sala, em ordem.
//
// Saber quem pode receber um evento consulta o banco. Quando cada goroutine
// montava o evento, consultava e enviava por conta própria, um estado antigo
// podia chegar depois do novo e ficar valendo: uma transmissão no ar aparecia
// como parada, e quem saía e voltava logo sumia da call para os outros. Aqui
// cada mudança entra na fila sob o mesmo r.mu em que acontece, e os eventos saem
// um por vez, nessa ordem.
//
// Nenhuma mudança de estado é pulada, mesmo que outra já a tenha desfeito: quem
// assistia a uma câmera que desligou e ligou precisa ver as duas para assinar de
// novo.

const (
	audienceRetryMin = 250 * time.Millisecond
	audienceRetryMax = 5 * time.Second
)

// roomEvent é um evento à espera de envio.
type roomEvent struct {
	// send monta e envia o evento. Roda sem locks.
	send func(allowed map[string]bool)
	// noAudience: send não usa a audiência, e allowed vem nil.
	noAudience bool
}

// eventQueue é a fila de um canal. O valor zero está pronto para uso. Pertence ao
// canal e não à sala: com o banco fora, o voice_leave de quem esvaziou uma sala pode
// ainda esperar quando a pessoa volta e outra sala é criada no lugar.
type eventQueue struct {
	mu      sync.Mutex // folha: nenhum outro lock é tomado com ele
	waiting []roomEvent
	sending bool
}

// enqueue põe um evento na fila.
func (r *Room) enqueue(event roomEvent) {
	q := r.events
	q.mu.Lock()
	defer q.mu.Unlock()
	q.waiting = append(q.waiting, event)
	if !q.sending {
		q.sending = true
		go r.sendEvents()
	}
}

// sendEvents esvazia a fila. Só há um por canal.
func (r *Room) sendEvents() {
	q := r.events
	for {
		q.mu.Lock()
		batch := q.waiting
		q.waiting = nil
		if len(batch) == 0 {
			q.sending = false
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()

		// Uma consulta serve a todos os que já esperavam. Ela vem depois de todos
		// entrarem na fila: a entrada de alguém conta com isso (checkAccess).
		var allowed map[string]bool
		known := false
		for _, event := range batch {
			if event.noAudience {
				event.send(nil)
				continue
			}
			if !known {
				allowed, known = r.audience(), true
			}
			event.send(allowed)
		}
	}
}

// audience retorna quem pode receber os eventos do canal agora. Com o banco fora,
// tenta de novo até conseguir: um evento descartado deixaria todos com o estado
// errado até o próximo. Só desiste, sem ninguém, quando o servidor está parando.
func (r *Room) audience() map[string]bool {
	if r.m.signaler.VoiceAudience == nil {
		return nil
	}
	closing := r.tickerStop
	for wait := audienceRetryMin; ; wait = min(2*wait, audienceRetryMax) {
		allowed, err := r.m.signaler.VoiceAudience(r.channelID)
		if err == nil {
			return allowed
		}
		if r.m.stopped.Load() {
			return nil
		}
		utils.Errorf("webrtc: falha ao buscar a audiência do canal %s, nova tentativa em %s: %v", r.channelID, wait, err)
		select {
		case <-time.After(wait):
		case <-closing: // a sala fechou: tenta já, uma vez
			closing = nil
		}
	}
}

// changeState muda o estado de voz do peer e distribui o resultado aos leitores
// do canal. change roda com peer.mu segurado e diz se há o que contar. Um peer que
// já saiu não muda mais: o voice_leave dele tem de ser a última notícia.
func (r *Room) changeState(peer *Peer, change func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peers[peer.userID] != peer {
		return
	}
	peer.mu.Lock()
	changed := change()
	peer.mu.Unlock()
	if changed {
		r.broadcastStateLocked(peer)
	}
}

// broadcastStateLocked distribui o estado atual do peer. O caller segura r.mu, sob
// o qual todo estado muda.
func (r *Room) broadcastStateLocked(peer *Peer) {
	state := peer.state()
	r.enqueue(roomEvent{send: func(allowed map[string]bool) {
		r.m.signaler.BroadcastToUsers(allowed, VoiceStateUpdate{
			Type:          EventTypeVoiceStateUpdate,
			ChannelID:     r.channelID,
			UserID:        state.UserID,
			Muted:         state.Muted,
			CameraOn:      state.CameraOn,
			ScreenSharing: state.ScreenSharing,
			ScreenAudio:   state.ScreenAudio,
		})
	}})
}

// broadcastSpeakers distribui o top-K da sala, como estiver na hora do envio.
func (r *Room) broadcastSpeakers() {
	r.enqueue(roomEvent{send: func(allowed map[string]bool) {
		r.mu.Lock()
		speakers := append([]string{}, r.lastTopK...)
		r.mu.Unlock()
		r.m.signaler.BroadcastToUsers(allowed, ActiveSpeakerUpdate{
			Type:      EventTypeActiveSpeakerUpdate,
			ChannelID: r.channelID,
			UserIDs:   speakers,
		})
	}})
}

// sendJoined envia a quem entrou o estado da sala. Vai pela fila, e é montado na
// hora do envio, para não chegar depois de um evento mais novo do que ele. A sinalização do peer espera por ele:
// um cliente que manda o offer sem esperar não recebe a resposta antes de saber
// que entrou.
func (r *Room) sendJoined(peer *Peer, clientID string) {
	joined := make(chan struct{})
	_ = peer.enqueue(func() error {
		select {
		case <-joined:
		case <-peer.renegStop:
		}
		return nil
	})
	r.enqueue(roomEvent{noAudience: true, send: func(map[string]bool) {
		defer close(joined)
		if r.m.signaler.SendToClient == nil {
			return
		}
		r.m.signaler.SendToClient(clientID, VoiceJoined{
			Type:           EventTypeVoiceJoined,
			ChannelID:      r.channelID,
			PeerID:         peer.id,
			VideoCodec:     r.m.cfg.VoiceVideoCodec,
			Members:        r.members(),
			ActiveSpeakers: r.currentTopK(),
			ReceiveSlots:   peer.receiveSlots,
		})
	}})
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
func (r *Room) broadcastLeave(peer *Peer) {
	ownerClient := peer.ownerClientID()
	r.enqueue(roomEvent{send: func(allowed map[string]bool) {
		leave := VoiceLeave{
			Type:      EventTypeVoiceLeave,
			ChannelID: r.channelID,
			UserID:    peer.userID,
			PeerID:    peer.id,
		}
		r.m.signaler.BroadcastToUsers(allowed, leave)
		if !allowed[peer.userID] && ownerClient != "" && r.m.signaler.SendToClient != nil {
			r.m.signaler.SendToClient(ownerClient, leave)
		}
	}})
}

// notifyClosed avisa o usuário de que a sala acabou. Vai a todas as conexões
// dele, então leva o canal: sem ele, um cliente em call em outro canal não sabia
// se o aviso era da call dele.
func (r *Room) notifyClosed(userID string) {
	r.enqueue(roomEvent{noAudience: true, send: func(map[string]bool) {
		r.m.signaler.SendToUser(userID, VoiceError{
			Type:      "error",
			Message:   "sala de voz encerrada",
			Code:      CodeVoiceRoomClosed,
			ChannelID: r.channelID,
		})
	}})
}

// recheckAccess tira da sala quem não pode mais estar nela. Passa pela fila porque
// consulta o mesmo que a audiência, com as mesmas novas tentativas.
func (r *Room) recheckAccess() {
	r.enqueue(roomEvent{noAudience: true, send: func(map[string]bool) {
		// Antes da consulta: quem entra durante ela é checado pela própria entrada, e
		// pode não estar na resposta.
		if peers := r.peerList(); len(peers) > 0 {
			r.removeForbidden(peers, r.audience())
		}
	}})
}

// checkAccess confere de novo a permissão de quem acabou de entrar. A checagem do
// voice_join vem antes, e a entrada pode esperar segundos pela resposta de uma conexão
// antiga: quem perdesse a permissão nesse meio tempo ficaria na call, porque
// recheckAccess ainda não o via na sala. O caller segura r.mu, com o peer já nela.
func (r *Room) checkAccess(peer *Peer) {
	r.enqueue(roomEvent{send: func(allowed map[string]bool) {
		r.removeForbidden([]*Peer{peer}, allowed)
	}})
}

// removeForbidden tira da sala os peers que não estão em allowed. Sem uma resposta
// do banco (ver audience), não tira ninguém.
func (r *Room) removeForbidden(peers []*Peer, allowed map[string]bool) {
	if r.m.signaler.VoiceAudience == nil || r.m.stopped.Load() {
		return
	}
	for _, peer := range peers {
		if !allowed[peer.userID] {
			peer.sendError(ErrVoiceForbidden)
			r.removePeer(peer)
		}
	}
}
