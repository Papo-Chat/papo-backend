package webrtc

import (
	"papo/internal/models"

	"github.com/pion/webrtc/v4"
)

// Republicação no mesmo mid.
//
// Um cliente que desliga a câmera (ou a tela, ou o áudio da tela) mantendo a
// m-line sendonly e volta a ligar depois continua no mesmo transceiver: o pion
// mantém o receiver e a TrackRemote, e o OnTrack não dispara de novo. Sem
// OnTrack, onIncomingTrack nunca anunciava a volta. Aqui a volta é anunciada
// pelo primeiro pacote RTP novo lido da track, nunca só pela intenção:
//
//   - quando o kind para, o reader da track começa (se ainda não lia, por não
//     ter tido assinante): o que a publicação anterior deixou no buffer do
//     receiver é lido e descartado enquanto nada está armado, e a confirmação
//     não depende de alguém assinar;
//   - quando volta, o anúncio é armado com o sequence number mais novo já
//     lido: só um pacote mais novo do que ele confirma, nunca um atrasado da
//     publicação anterior;
//   - o anúncio vale para a época em que foi armado: parar ou voltar de novo,
//     trocar a track ou fechar o peer o cancela. A track de um receiver que o
//     pion parou (m-line inactive) não lê mais pacotes e nunca é anunciada.

// republishConfirmation é um anúncio armado num fanout: fire roda no primeiro
// pacote com sequence number mais novo que after (-1: qualquer pacote).
type republishConfirmation struct {
	after int32
	fire  func()
}

// restartedKinds lista os kinds que voltam a publicar num mid que já tinham:
// o papel é conhecido, estava inativo e está ativo nesta oferta.
func restartedKinds(previousRoles, previousActive, active map[string]trackRole) []string {
	var kinds []string
	for mid, role := range active {
		if _, known := previousRoles[mid]; !known || previousActive[mid] == role {
			continue
		}
		if kind := publishedKindOf(role); kind != "" {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

func publishedKindOf(role trackRole) string {
	switch role {
	case roleCamera:
		return "video"
	case roleScreen:
		return "screen"
	case roleScreenAudio:
		return "screen_audio"
	}
	return ""
}

// bumpPublishEpoch invalida o anúncio armado para kind, se houver.
func (p *Peer) bumpPublishEpoch(kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishEpoch[kind]++
}

// drainStopped faz o reader da track de kind, que acabou de parar, ler o que
// ficou no buffer e o que ainda chegar dela.
func (p *Peer) drainStopped(kind string) {
	p.mu.Lock()
	track := p.retainedTrackLocked(kind)
	p.mu.Unlock()
	if f := p.fanoutFor(kind, track); f != nil {
		f.start()
	}
}

// retainedTrackLocked é a última track recebida para kind, ativa ou não. O
// caller segura p.mu.
func (p *Peer) retainedTrackLocked(kind string) *webrtc.TrackRemote {
	switch kind {
	case "video":
		return p.videoTrack
	case "screen":
		return p.screenTrack
	case "screen_audio":
		return p.screenAudioTrack
	}
	return nil
}

// armRepublish anuncia kind como publicado de novo, e religa os slots que o
// assinam, quando chegar RTP novo na track que ele já tinha.
func (p *Peer) armRepublish(kind string) {
	track := p.trackOfKind(kind)
	if track == nil {
		// Nenhum pacote chegou antes da parada: o OnTrack ainda vai disparar.
		return
	}
	p.mu.Lock()
	epoch := p.publishEpoch[kind]
	p.mu.Unlock()
	f := p.fanoutFor(kind, track)
	if f == nil {
		return
	}
	f.confirmRepublish(func() {
		state, current, changed := p.markRepublished(kind, epoch, track)
		if !current {
			return
		}
		if changed {
			p.room.broadcastState(state)
		}
		p.room.rebindPublishedTrack(p, kind, track)
	})
}

// markRepublished marca kind como publicado se a época ainda é epoch e track
// ainda é a do kind, sob o mesmo lock que a parada usa: uma parada que chega
// depois desmarca, e uma que chegou antes vence.
func (p *Peer) markRepublished(kind string, epoch uint64, track *webrtc.TrackRemote) (models.VoiceState, bool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.publishEpoch[kind] != epoch || p.trackOfKindLocked(kind) != track {
		return models.VoiceState{}, false, false
	}
	var published *bool
	switch kind {
	case "video":
		published = &p.cameraOn
	case "screen":
		published = &p.screenSharing
	case "screen_audio":
		published = &p.screenAudio
	default:
		return models.VoiceState{}, false, false
	}
	changed := !*published
	*published = true
	return p.stateLocked(), true, changed
}

// confirmRepublish arma fire para o primeiro pacote mais novo do que todos os
// já lidos (substitui um anúncio anterior ainda não disparado).
func (f *fanout) confirmRepublish(fire func()) {
	f.republish.Store(&republishConfirmation{after: f.newestSeq.Load(), fire: fire})
}

// noteRead é chamado pelo reader a cada pacote, antes de distribuí-lo.
func (f *fanout) noteRead(seq uint16) {
	if armed := f.republish.Load(); armed != nil &&
		(armed.after < 0 || seqNewer(seq, uint16(armed.after))) &&
		f.republish.CompareAndSwap(armed, nil) {
		go armed.fire()
	}
	if newest := f.newestSeq.Load(); newest < 0 || seqNewer(seq, uint16(newest)) {
		f.newestSeq.Store(int32(seq))
	}
}

// seqNewer compara sequence numbers RTP com wraparound (RFC 3550).
func seqNewer(a, b uint16) bool {
	return a != b && a-b < 1<<15
}
