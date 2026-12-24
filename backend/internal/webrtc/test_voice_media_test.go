package webrtc

import "testing"

// Um vídeo que ninguém assiste é lido assim mesmo: o que não é lido sai como
// perdido no feedback TWCC e derruba a estimativa de banda do publisher.
func TestUnwatchedVideoIsRead(t *testing.T) {
	for _, kind := range republishKinds()[:2] {
		t.Run(kind.kind, func(t *testing.T) {
			h, a, _, pub := republishRoom(t, kind)
			h.waitDrained(a, kind.kind, uint16(pub.seq.Load()))
		})
	}
}
