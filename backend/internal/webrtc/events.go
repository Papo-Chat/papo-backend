package webrtc

import "papo/internal/models"

// Tipos de eventos outbound de voz (contrato da seção 7 do plano). Os
// valores são idênticos aos EventType correspondentes do pacote websocket;
// ficam neste pacote para evitar ciclo de import (websocket importa webrtc
// para despachar os eventos inbound; webrtc não importa websocket).
const (
	EventTypeVoiceJoined         = "voice_joined"
	EventTypeVoiceAnswer         = "voice_answer"
	EventTypeVoiceICECandidate   = "voice_ice_candidate"
	EventTypeVoiceStateUpdate    = "voice_state_update"
	EventTypeVoiceLeave          = "voice_leave"
	EventTypeActiveSpeakerUpdate = "active_speaker_update"
	EventTypeVoiceAudioRoutes    = "voice_audio_routes"
	EventTypeVoiceVideoRoutes    = "voice_video_routes"
)

// Códigos de erro dos eventos de voz (evento `error` com `code`).
const (
	CodeVoiceNotFound         = "voice-not-found"
	CodeVoiceForbidden        = "voice-forbidden"
	CodeVoiceRoomFull         = "voice-room-full"
	CodeVoiceAlreadyInRoom    = "voice-already-in-room"
	CodeVoiceCodecUnsupported = "voice-codec-unsupported"
	CodeVoiceInvalidSDP       = "voice-invalid-sdp"
	CodeVoiceRateLimited      = "voice-rate-limited"
	CodeVoiceRoomClosed       = "voice-room-closed"
)

// VoiceError é o evento de erro de voz enviado ao cliente. O shape estende o
// ErrorOutbound do websocket (type/message/code) com ChannelID e PeerID nos
// erros assíncronos de sinalização (que não respondem diretamente a um comando
// do cliente e podem chegar depois de uma reconexão na mesma sala).
type VoiceError struct {
	Type      string `json:"type"`
	Message   string `json:"message"`
	Code      string `json:"code,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
	PeerID    string `json:"peer_id,omitempty"`
}

// VoiceJoined é o estado inicial enviado em unicast ao late joiner
// (identidade do peer, codec de vídeo da sala, membros e active speakers).
type VoiceJoined struct {
	Type           string              `json:"type"`
	ChannelID      string              `json:"channel_id"`
	PeerID         string              `json:"peer_id"`
	VideoCodec     string              `json:"video_codec"`
	Members        []models.VoiceState `json:"members"`
	ActiveSpeakers []string            `json:"active_speakers"`
	ReceiveSlots   ReceiveSlots        `json:"receive_slots"`
}

// VoiceAnswer é a resposta SDP a um voice_offer do cliente (unicast).
type VoiceAnswer struct {
	Type      string `json:"type"`
	ChannelID string `json:"channel_id"`
	PeerID    string `json:"peer_id"`
	SDP       string `json:"sdp"`
}

// VoiceOffer é a oferta SDP de uma renegociação iniciada pelo servidor
// (ex.: novo slot de vídeo sem slot livre), respondida pelo cliente com
// voice_answer.
type VoiceOffer struct {
	Type      string `json:"type"`
	ChannelID string `json:"channel_id"`
	PeerID    string `json:"peer_id"`
	SDP       string `json:"sdp"`
}

// VoiceICECandidate é um candidate trickle de ICE (unicast). SDPMid e
// SDPMLineIndex apontam para a m-line do candidate (null quando o browser
// não informa).
type VoiceICECandidate struct {
	Type          string  `json:"type"`
	ChannelID     string  `json:"channel_id"`
	PeerID        string  `json:"peer_id"`
	Candidate     string  `json:"candidate"`
	SDPMid        *string `json:"sdp_mid,omitempty"`
	SDPMLineIndex *int    `json:"sdp_mline_index,omitempty"`
}

// VoiceStateUpdate é a mudança de estado de um usuário na call (mic/câmera/
// screen share/áudio da tela), distribuída aos leitores do canal de voz
// (inclui quem está fora da call). ScreenAudio=true indica que a faixa de
// áudio da transmissão já chegou ao SFU e pode ser assinada
// (track_subscribe kind=screen_audio).
type VoiceStateUpdate struct {
	Type          string `json:"type"`
	ChannelID     string `json:"channel_id"`
	UserID        string `json:"user_id"`
	Muted         bool   `json:"muted"`
	CameraOn      bool   `json:"camera_on"`
	ScreenSharing bool   `json:"screen_sharing"`
	ScreenAudio   bool   `json:"screen_audio"`
}

// VoiceLeave é a saída de um usuário da call (explícita, WS caiu, sessão
// revogada ou sala destruída), distribuída aos leitores do canal de voz.
// PeerID identifica o peer que saiu, para um cliente que saiu e reentrou em
// seguida na mesma sala não confundir o voice_leave atrasado do peer anterior
// com o da call atual.
type VoiceLeave struct {
	Type      string `json:"type"`
	ChannelID string `json:"channel_id"`
	UserID    string `json:"user_id"`
	PeerID    string `json:"peer_id"`
}

// ActiveSpeakerUpdate é o top-K de active speakers da sala, distribuído aos
// leitores do canal de voz (apenas para a UI destacar quem está falando).
type ActiveSpeakerUpdate struct {
	Type      string   `json:"type"`
	ChannelID string   `json:"channel_id"`
	UserIDs   []string `json:"user_ids"`
}

// VoiceAudioRoute associa a track de um slot de áudio do SFU ao publisher
// atualmente encaminhado naquele slot. TrackID é o ID da TrackLocalStaticRTP
// ("papo-audio-N" para microfone, "papo-screen-audio-N" para o áudio de uma
// transmissão), exposto no browser como RTCTrackEvent.track.id. Kind é
// "audio" (microfone) ou "screen_audio" (áudio da transmissão).
type VoiceAudioRoute struct {
	TrackID string `json:"track_id"`
	UserID  string `json:"user_id"`
	Kind    string `json:"kind"`
}

// VoiceAudioRoutes é um snapshot completo, específico do subscriber, das
// rotas de áudio atualmente recebidas por sua PeerConnection. É enviado em
// unicast apenas para a conexão dona do signaling sempre que a associação de
// slots muda. Um snapshot vazio remove todas as associações anteriores.
//
// Revision cresce a cada snapshot do peer (um contador para áudio e vídeo).
// Os snapshots são montados sob o lock do peer mas enviados depois de
// soltá-lo, então dois deles podem chegar fora de ordem: o cliente ignora um
// voice_audio_routes com revision menor que a do último voice_audio_routes
// que aplicou, e o mesmo para voice_video_routes. A comparação é por tipo de
// evento: um voice_video_routes com revision menor que a do último
// voice_audio_routes é válido.
type VoiceAudioRoutes struct {
	Type      string            `json:"type"`
	ChannelID string            `json:"channel_id"`
	PeerID    string            `json:"peer_id"`
	Revision  uint64            `json:"revision"`
	Routes    []VoiceAudioRoute `json:"routes"`
}

// VoiceVideoRoute associa um slot de vídeo do SFU ao publisher e ao tipo de
// mídia (câmera ou tela) que ele encaminha agora. TrackID é o ID da
// TrackLocalStaticRTP ("papo-video-N"), o mesmo msid que o cliente vê.
//
// RTPRouteID é um identificador de época de atribuição (uint32 > 0), único
// dentro desta PeerConnection e distinto dos SSRCs da sessão, carimbado como o
// único CSRC RFC 3550 (CC=1, adaptação do mixer de troca de mídia da RFC 7667
// §3.6.2) em cada pacote RTP encaminhado para essa atribuição. Diferente de um
// CSRC estável por participante, o valor gira a cada reutilização do slot ou
// troca de track do mesmo publisher, permitindo ao cliente descartar pacotes
// atrasados da atribuição anterior e pacotes antecipados da próxima antes de
// decodificar.
//
// Paused diz que o servidor parou de mandar este vídeo a este participante
// porque ele não cabe no link dele e atrasava a voz. O servidor tenta de novo
// sozinho; a rota continua a mesma e a imagem volta com um keyframe.
type VoiceVideoRoute struct {
	TrackID    string `json:"track_id"`
	UserID     string `json:"user_id"`
	Kind       string `json:"kind"` // "video" (câmera) | "screen"
	RTPRouteID uint32 `json:"rtp_route_id"`
	Paused     bool   `json:"paused"`
}

// VoiceVideoRoutes é o snapshot completo das rotas de vídeo recebidas pela
// PeerConnection do subscriber, no mesmo formato de VoiceAudioRoutes. Um
// snapshot vazio remove todas as rotas.
type VoiceVideoRoutes struct {
	Type      string            `json:"type"`
	ChannelID string            `json:"channel_id"`
	PeerID    string            `json:"peer_id"`
	Revision  uint64            `json:"revision"`
	Routes    []VoiceVideoRoute `json:"routes"`
}
