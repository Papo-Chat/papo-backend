package services

import "testing"

// TestHasSpoilerFileNamePrefix cobre a convenção do Discord: só o prefixo
// SPOILER_ exato (sensível a maiúsculas), no nome como é gravado.
func TestHasSpoilerFileNamePrefix(t *testing.T) {
	cases := map[string]bool{
		"SPOILER_foto.png":       true,
		"SPOILER_":               true,
		"pasta/SPOILER_foto.png": true,
		"  SPOILER_foto.png":     true,
		"spoiler_photo.png":      false,
		"Spoiler_foto.png":       false,
		"SPOILERfoto.png":        false,
		"foto_SPOILER_.png":      false,
		"SPOILER_/foto.png":      false,
		"":                       false,
	}
	for name, want := range cases {
		if got := hasSpoilerFileNamePrefix(name); got != want {
			t.Errorf("hasSpoilerFileNamePrefix(%q) = %v, esperava %v", name, got, want)
		}
	}
}
