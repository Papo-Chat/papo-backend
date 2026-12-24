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

func defaultReceiveSlots(cfg *config.Config) ReceiveSlots {
	return ReceiveSlots{
		Video:       cfg.VoiceVideoSlots,
		Audio:       cfg.VoiceAudioSlots,
		ScreenAudio: cfg.VoiceScreenAudioSlots,
	}
}
