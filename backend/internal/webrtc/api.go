package webrtc

import (
	"fmt"

	"papo/internal/config"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// webrtcAPI encapsula a API do pion compartilhada por todas as
// PeerConnections (MediaEngine com o codec único da sala + registry de
// interceptors). Compartilhada: o codec de vídeo é global (VOICE_VIDEO_CODEC)
// e o registry cria o interceptor por PC (Build(id)).
type webrtcAPI struct {
	*webrtc.API
	videoCodec webrtc.RTPCodecParameters
	// iceMux é o ICEUDPMux compartilhado (todas as PCs usam a mesma porta UDP
	// — VOICE_ICE_UDP_PORT). Nil quando o mux está desligado (porta 0).
	// Encerrado em Manager.Shutdown.
	iceMux ice.UDPMux
}

// videoCodecCapability mapeia o nome do codec (VOICE_VIDEO_CODEC) para a
// capacidade RTP. vp8 é o default (denominador comum de send+receive em
// Chrome/Firefox/Safari — D6).
func videoCodecCapability(name string) (webrtc.RTPCodecParameters, bool) {
	switch name {
	case "vp8":
		return webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeVP8,
				ClockRate: 90000,
				Channels:  0,
			},
		}, true
	case "vp9":
		return webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeVP9,
				ClockRate: 90000,
				Channels:  0,
			},
		}, true
	case "h264":
		return webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeH264,
				ClockRate: 90000,
				Channels:  0,
				SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;" +
					"profile-level-id=4d0032",
			},
		}, true
	default:
		return webrtc.RTPCodecParameters{}, false
	}
}

// srtpReplayWindow é a janela de replay do SRTP, em pacotes (a mesma ordem do
// libwebrtc, que usa 1024).
const srtpReplayWindow = 1024

// newSharedAPI monta a API compartilhada (D6/D9):
//   - MediaEngine: opus (áudio) + codec de vídeo da sala (D6);
//   - header extensions: audio-level (RFC 6464, detecção de active speaker) e
//     abs-send-time (insumo do GCC);
//     TWCC feedback vem dos defaults; a extensão TWCC nos pacotes
//     de saída é registrada explicitamente abaixo para o GCC send-side.
//   - interceptors: NACK/RTX (ambos sentidos) + RTCP reports + TWCC + stats
//     (RegisterDefaultInterceptors), GCC (SendSideBWE, com pacer próprio) e o
//     interceptor de audio-level (RFC 6464, não existe no pion — active_speaker.go).
func newSharedAPI(cfg *config.Config, m *Manager) (*webrtcAPI, error) {
	videoCodec, ok := videoCodecCapability(cfg.VoiceVideoCodec)
	if !ok {
		return nil, fmt.Errorf("codec de vídeo %q não suportado (use vp8, vp9 ou h264)", cfg.VoiceVideoCodec)
	}

	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeOpus,
			ClockRate: 48000,
			Channels:  2,
		},
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	if err := mediaEngine.RegisterCodec(videoCodec, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// Audio-level (RFC 6464) nas m-lines de áudio: alimenta a detecção de
	// active speaker (o browser envia na track do getUserMedia).
	if err := mediaEngine.RegisterHeaderExtension(
		webrtc.RTPHeaderExtensionCapability{URI: sdp.AudioLevelURI}, webrtc.RTPCodecTypeAudio,
	); err != nil {
		return nil, err
	}
	// abs-send-time nas m-lines de vídeo: insumo da estimativa de banda GCC (D9).
	if err := mediaEngine.RegisterHeaderExtension(
		webrtc.RTPHeaderExtensionCapability{URI: sdp.ABSSendTimeURI}, webrtc.RTPCodecTypeVideo,
	); err != nil {
		return nil, err
	}

	registry := &interceptor.Registry{}

	// GCC: estima a banda por PC a partir do feedback TWCC do subscriber.
	//
	// O default do pion começa em 10 kbps, muito baixo para vídeo e capaz de
	// deixar screen share pixelado/baixo-FPS por vários segundos. Também não
	// usamos um segundo pacing interceptor: o SendSideBWE já possui seu próprio
	// pacer, então encadear outro pacer aplicava limitação duas vezes.
	estimatorFactory, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) {
		return gcc.NewSendSideBWE(
			gcc.SendSideBWEInitialBitrate(4_000_000),
			gcc.SendSideBWEMinBitrate(150_000),
			gcc.SendSideBWEMaxBitrate(20_000_000),
		)
	})
	if err != nil {
		return nil, err
	}
	registry.Add(estimatorFactory)

	// Defaults: NACK (send+recv), RTCP reports, simulcast ext headers, stats
	// e TWCC (header extension + feedback + sender).
	if err := webrtc.RegisterDefaultInterceptors(mediaEngine, registry); err != nil {
		return nil, err
	}

	// O GCC send-side precisa que cada RTP de saída carregue
	// transport-wide sequence number.
	if err := webrtc.ConfigureTWCCHeaderExtensionSender(mediaEngine, registry); err != nil {
		return nil, err
	}

	// Audio-level (RFC 6464): observa os pacotes de áudio recebidos e
	// reporta o nível por SSRC (active_speaker.go).
	registry.Add(newAudioLevelFactory(m))

	// ICEUDPMux (VOICE_ICE_UDP_PORT): todas as PeerConnections compartilham a
	// mesma porta UDP (multiplexado por ufrag) — deploy/firewall previsível
	// (uma porta, não uma faixa efêmera 1–65535). Criado ANTES de qualquer PC
	// e encerrado em Manager.Shutdown. Porta 0 desliga (portas efêmeras).
	// Porta em uso → erro no boot (falha clara, não ICE flaky em runtime).
	var settingEngine webrtc.SettingEngine

	// Sem RTX, uma retransmissão usa o mesmo SSRC e SSN do pacote original, e a
	// proteção de replay do SRTP só a aceita dentro desta janela. O default do
	// pion (64 pacotes) é menor que um RTT numa transmissão de tela em alta
	// taxa: a perda era pedida por NACK, chegava e era descartada.
	settingEngine.SetSRTPReplayProtectionWindow(srtpReplayWindow)

	var iceMux ice.UDPMux
	if cfg.VoiceICEUDPPort > 0 {
		mux, err := ice.NewMultiUDPMuxFromPort(cfg.VoiceICEUDPPort)
		if err != nil {
			return nil, fmt.Errorf("falha ao criar o ICEUDPMux na porta %d (em uso?): %w", cfg.VoiceICEUDPPort, err)
		}
		settingEngine.SetICEUDPMux(mux)
		iceMux = mux
	}

	return &webrtcAPI{
		API: webrtc.NewAPI(
			webrtc.WithMediaEngine(mediaEngine),
			webrtc.WithInterceptorRegistry(registry),
			webrtc.WithSettingEngine(settingEngine),
		),
		videoCodec: videoCodec,
		iceMux:     iceMux,
	}, nil
}

// iceServers monta os ICE servers do pion para as PeerConnections do SFU.
// TURN fica somente no cliente, via GET /voice/ice-servers, onde recebe as
// credenciais efêmeras por usuário. Adicionar TURN aqui sem Username/Credential
// faz o pion rejeitar a configuração ao criar a PeerConnection.
func (m *Manager) iceServers() []webrtc.ICEServer {
	servers := make([]webrtc.ICEServer, 0, 1)
	if len(m.cfg.STUNURLs) > 0 {
		servers = append(servers, webrtc.ICEServer{URLs: m.cfg.STUNURLs})
	}
	return servers
}
