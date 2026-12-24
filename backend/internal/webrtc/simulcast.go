package webrtc

import (
	"strings"

	"github.com/pion/sdp/v3"
)

// withoutSimulcast deixa uma só camada nas m-lines que oferecem simulcast.
//
// Encaminhamos uma camada por publicação. Com as outras aceitas no answer, o
// browser manda todas, cada uma chega como uma track nova que toma o lugar da
// anterior, e o vídeo some para quem assiste quando a que ficou é pausada. O
// answer recusa as demais (RFC 8853 §5.3.2) e o browser para de mandá-las.
//
// Fica a última: os clientes listam da menor para a maior, e a maior é o que um
// cliente sem simulcast manda. Recusar todas não serve, porque o Chromium não
// declara o SSRC de uma m-line com simulcast e só o rid diz ao pion de quem é o
// pacote.
func withoutSimulcast(sdpStr string) string {
	if !strings.Contains(sdpStr, "a=simulcast:") {
		return sdpStr
	}
	var desc sdp.SessionDescription
	if err := desc.UnmarshalString(normalizeSDP(sdpStr)); err != nil {
		return sdpStr
	}
	for _, media := range desc.MediaDescriptions {
		simulcast, ok := media.Attribute("simulcast")
		if !ok {
			continue
		}
		kept := lastSentLayer(simulcast)
		attributes := media.Attributes[:0]
		for _, attribute := range media.Attributes {
			switch attribute.Key {
			case "simulcast":
				if kept == "" {
					continue
				}
				attribute.Value = "send " + kept
			case "rid":
				if rid, _, _ := strings.Cut(attribute.Value, " "); rid != kept {
					continue
				}
			}
			attributes = append(attributes, attribute)
		}
		media.Attributes = attributes
	}
	out, err := desc.Marshal()
	if err != nil {
		return sdpStr
	}
	return string(out)
}

// lastSentLayer retorna o rid da última camada que o autor da SDP oferece mandar
// ("send q;h,h2;~f" → "f"). Alternativas vêm separadas por vírgula, e o til marca
// uma camada pausada.
func lastSentLayer(simulcast string) string {
	fields := strings.Fields(simulcast)
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] != "send" {
			continue
		}
		layers := strings.Split(fields[i+1], ";")
		first, _, _ := strings.Cut(layers[len(layers)-1], ",")
		return strings.TrimPrefix(first, "~")
	}
	return ""
}
