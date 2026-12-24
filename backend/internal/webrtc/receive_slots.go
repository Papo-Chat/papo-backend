package webrtc

import "papo/internal/config"

// ReceiveSlots é quantas faixas o servidor envia ao mesmo tempo a um
// participante: as m-lines receptoras que o primeiro voice_offer deve ter. Zero
// significa desligado, por isso os campos não usam omitempty.
type ReceiveSlots struct {
	Video       int `json:"video"`        // câmeras e telas somadas
	Audio       int `json:"audio"`        // microfones
	ScreenAudio int `json:"screen_audio"` // áudio de transmissões
}

// ReceiveSlotsRequest é quanto o cliente quer receber, enviado no voice_join. Um
// campo ausente pede o padrão do servidor.
type ReceiveSlotsRequest struct {
	Video       *uint `json:"video"`
	Audio       *uint `json:"audio"`
	ScreenAudio *uint `json:"screen_audio"`
}

// grantReceiveSlots combina o pedido do cliente com o que o servidor permite.
func grantReceiveSlots(cfg *config.Config, want ReceiveSlotsRequest) ReceiveSlots {
	grant := func(want *uint, standard, limit int) int {
		if want == nil {
			return standard
		}
		return int(min(*want, uint(limit)))
	}
	standard, limit := defaultReceiveSlots(cfg), maxReceiveSlots(cfg)
	return ReceiveSlots{
		Video:       grant(want.Video, standard.Video, limit.Video),
		Audio:       grant(want.Audio, standard.Audio, limit.Audio),
		ScreenAudio: grant(want.ScreenAudio, standard.ScreenAudio, limit.ScreenAudio),
	}
}

// defaultReceiveSlots é o que recebe um cliente que não pede nada.
func defaultReceiveSlots(cfg *config.Config) ReceiveSlots {
	return ReceiveSlots{
		Video:       cfg.VoiceVideoSlots,
		Audio:       cfg.VoiceAudioSlots,
		ScreenAudio: cfg.VoiceScreenAudioSlots,
	}
}

// maxReceiveSlots é o máximo que um cliente pode pedir, nunca menos que o padrão.
func maxReceiveSlots(cfg *config.Config) ReceiveSlots {
	standard := defaultReceiveSlots(cfg)
	return ReceiveSlots{
		Video:       max(cfg.VoiceMaxVideoSlots, standard.Video),
		Audio:       max(cfg.VoiceMaxAudioSlots, standard.Audio),
		ScreenAudio: max(cfg.VoiceMaxScreenAudioSlots, standard.ScreenAudio),
	}
}
