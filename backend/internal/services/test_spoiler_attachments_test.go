package services

import (
	"errors"
	"testing"
)

// TestValidateSpoilerAttachments cobre a regra de spoiler em attachment usado
// por embed: só a marcação explícita num arquivo que é image ou thumbnail de
// embed é rejeitada; o prefixo SPOILER_ sozinho e a marcação dos outros
// attachments passam.
func TestValidateSpoilerAttachments(t *testing.T) {
	imageOn := func(name string) []EmbedInput {
		return []EmbedInput{{Title: "x", Image: &EmbedMediaInput{AttachmentName: name}}}
	}
	cases := []struct {
		name        string
		embeds      []EmbedInput
		attachments []AttachmentInput
		wantErr     bool
	}{
		{name: "sem attachments", embeds: imageOn("foto.png")},
		{
			name:        "spoiler sem embeds",
			attachments: []AttachmentInput{{OriginalFileName: "foto.png", Spoiler: true}},
		},
		{
			name:   "spoiler em outro attachment",
			embeds: imageOn("foto.png"),
			attachments: []AttachmentInput{
				{OriginalFileName: "foto.png"},
				{OriginalFileName: "outra.png", Spoiler: true},
			},
		},
		{
			name:        "prefixo SPOILER_ sem marcação explícita",
			embeds:      imageOn("SPOILER_foto.png"),
			attachments: []AttachmentInput{{OriginalFileName: "SPOILER_foto.png"}},
		},
		{
			name:        "spoiler na image do embed",
			embeds:      imageOn("foto.png"),
			attachments: []AttachmentInput{{OriginalFileName: "foto.png", Spoiler: true}},
			wantErr:     true,
		},
		{
			name:        "spoiler na thumbnail do embed",
			embeds:      []EmbedInput{{Title: "x", Thumbnail: &EmbedMediaInput{AttachmentName: "foto.png"}}},
			attachments: []AttachmentInput{{OriginalFileName: "foto.png", Spoiler: true}},
			wantErr:     true,
		},
		{
			name:   "nome comparado como é gravado",
			embeds: imageOn("foto.png"),
			attachments: []AttachmentInput{
				{OriginalFileName: "outra.png", Spoiler: true},
				{OriginalFileName: "pasta/foto.png", Spoiler: true},
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSpoilerAttachments(tc.embeds, tc.attachments)
			if tc.wantErr {
				if !errors.Is(err, ErrSpoilerOnEmbedAttachment) {
					t.Fatalf("esperava ErrSpoilerOnEmbedAttachment, obtive %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("erro inesperado: %v", err)
			}
		})
	}
}
