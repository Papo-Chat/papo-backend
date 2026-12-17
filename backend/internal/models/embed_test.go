package models

import (
	"encoding/json"
	"strings"
	"testing"
)

// O link da mensagem sai como source_url, ao lado da URL canônica; o embed
// customizado não tem link de origem.
func TestEmbedExposesSourceURLOnlyForLinkPreviews(t *testing.T) {
	key, canonical := "https://example.com/post?id=1", "https://www.example.com/post"
	data, err := json.Marshal(Embed{SourceType: "link", CacheKey: &key, URL: &canonical})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		URL       string `json:"url"`
		SourceURL string `json:"source_url"`
	}
	if err := json.Unmarshal(data, &got); err != nil || got.SourceURL != key || got.URL != canonical {
		t.Fatalf("esperava source_url %q e url %q, obtive %s", key, canonical, data)
	}

	custom, err := json.Marshal(Embed{SourceType: "custom", URL: &canonical})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(custom), "source_url") {
		t.Fatalf("embed customizado não deveria ter source_url: %s", custom)
	}
}
