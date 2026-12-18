package services

import (
	"encoding/json"
	"net/url"
	"testing"

	"papo/internal/models"
	"papo/internal/storage"
)

func TestOEmbedPlayerDimensions(t *testing.T) {
	const short = "https://www.youtube.com/shorts/abcdefghijk"
	const player = "https://www.youtube.com/embed/abcdefghijk"
	const post = "https://www.tiktok.com/@example/video/1234567890123456789"
	for _, tc := range []struct {
		name, page, body, address string
		width, height             int
	}{
		{"portrait with landscape poster", short, `{"type":"video","width":113,"height":200,"thumbnail_width":480,"thumbnail_height":360,"html":"ignored"}`, player, 113, 200},
		{"landscape short", short, `{"type":"video","width":200,"height":113}`, player, 200, 113},
		{"string dimensions", post, `{"type":"video","width":"325","height":"578"}`, "", 325, 578},
		{"incomplete pair", short, `{"type":"video","width":200}`, player, 0, 0},
		{"invalid pair", short, `{"type":"video","width":"100%","height":500}`, player, 0, 0},
		{"oversized pair", post, `{"type":"video","width":65536,"height":50}`, "", 0, 0},
		{"photo", post, `{"type":"photo","width":500,"height":500}`, "", 0, 0},
		{"unknown page", "https://www.tiktok.com/@example", `{"type":"video","width":500,"height":500}`, "", 0, 0},
		{"other host", "https://example.org/@example/video/1234567890123456789", `{"type":"video","width":500,"height":500}`, "", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, err := url.Parse(tc.page)
			if err != nil {
				t.Fatal(err)
			}
			var result oembedResult
			if err := json.Unmarshal([]byte(tc.body), &result); err != nil {
				t.Fatal(err)
			}
			media := result.playerMedia(target)
			if tc.address == "" && tc.width == 0 {
				if media != nil {
					t.Fatal("unexpected video")
				}
				return
			}
			if media == nil || media.MimeType != nil {
				t.Fatal("expected a provider player")
			}
			if (media.URL == nil) != (tc.address == "") || media.URL != nil && *media.URL != tc.address {
				t.Fatal("unexpected player address")
			}
			if tc.width == 0 {
				if media.Width != nil || media.Height != nil {
					t.Fatal("kept invalid dimensions")
				}
			} else if media.Width == nil || media.Height == nil || *media.Width != tc.width || *media.Height != tc.height {
				t.Fatal("incorrect player size")
			}
		})
	}
}

// A provider page with no relay URL still needs its shape after a cache hit.
func TestOEmbedPlayerDimensionsSurviveCache(t *testing.T) {
	ctx := testCtx()
	key := "https://www.tiktok.com/@example/video/1234567890123456789"
	page, err := url.Parse(key)
	if err != nil {
		t.Fatal(err)
	}
	result := oembedResult{Type: "video", Width: 325, Height: 578}
	_, err = storage.UpsertLinkEmbed(ctx, models.Embed{
		SourceType:  embedSourceLink,
		FetchMethod: embedFetchOEmbed,
		CacheKey:    &key,
		URL:         &key,
		Video:       result.playerMedia(page),
	})
	if err != nil {
		t.Fatal(err)
	}
	cached, err := storage.GetEmbedByCacheKey(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	v := cached.Video
	if v == nil || v.Width == nil || *v.Width != 325 || v.Height == nil || *v.Height != 578 {
		t.Fatal("lost the player viewport")
	}
	if v.URL != nil || v.MimeType != nil {
		t.Fatal("a viewport must not create a relay source")
	}
}
