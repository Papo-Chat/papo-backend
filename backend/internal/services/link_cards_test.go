// Provider fixtures exercise the production fetch, storage and cache without contacting a site.
package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/storage"
)

func TestSocialGalleryPreservesQuotesAndLegacyPreview(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	var requests atomic.Int32
	const raw = "https://x.com/demo/status/10999001"
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		switch r.URL.String() {
		case "https://api.fxtwitter.com/2/status/10999001":
			return redditResponse(r, 200, `{"code":200,"status":{
				"type":{},"created_at":false,"created_timestamp":1700000000,"text":"`+strings.Repeat("界", 4193)+`",
				"author":{"name":"Example","screen_name":"demo","avatar_url":"https://pbs.twimg.com/a.png"},
				"media":{"photos":[{"url":"https://pbs.twimg.com/1.png","altText":"first"},
					{"url":"https://pbs.twimg.com/bad.png","altText":false},{"url":"https://pbs.twimg.com/1.png"},
					{"url":"https://pbs.twimg.com/2.png","altText":"last"}]},
				"quote":{"author":{"screen_name":"example"},"text":"`+strings.Repeat("a", 1025)+`","quote":{"text":"nested"}}
			}}`), nil
		case "https://pbs.twimg.com/1.png":
			return redditResponse(r, 200, string(pngAvatarBytes(28, 16))), nil
		case "https://pbs.twimg.com/a.png", "https://pbs.twimg.com/2.png":
			return redditResponse(r, 200, string(pngAvatarBytes(24, 16))), nil
		case "https://pbs.twimg.com/bad.png":
			return redditResponse(r, 404, ""), nil
		default:
			t.Fatal("unexpected provider request")
			return nil, nil
		}
	})
	user := newTestMessageUser(t)
	for _, fresh := range []bool{true, false} {
		card, changed, err := GetOrCreateEmbed(testCtx(), user.ID, raw)
		if err != nil || changed != fresh || card.Details == nil {
			t.Fatalf("post resolution changed=%v err=%v", changed, err)
		}
		d := card.Details
		if d.AuthorHandle != "demo" || card.Author == nil || card.Author.Name == nil || *card.Author.Name != "Example" || d.PublishedAt == nil || d.PublishedAt.Unix() != 1700000000 || !d.Truncated {
			t.Fatal("post metadata lost")
		}
		if card.Author == nil || card.Author.Media == nil || card.Thumbnail == nil || card.Thumbnail.MediaSHA == nil || *card.Title != "Example (@demo)" || utf8.RuneCountInString(*card.Description) != 4192 {
			t.Fatal("legacy display fields or avatar missing")
		}
		if d.Quote == nil || len(d.Quote.Text) != 1025 || d.Quote.AuthorHandle != "example" || len(card.Fields) != 1 || len(card.Fields[0].Value) != 1024 {
			t.Fatal("quote or legacy quote field lost")
		}
		if len(card.Pictures) != 2 || card.Pictures[0].AltText != "first" || card.Pictures[1].AltText != "last" || *card.Pictures[1].Width != 24 || card.Pictures[0].ID == card.Pictures[1].ID {
			t.Fatal("gallery order or identity lost")
		}
		data, err := json.Marshal(card)
		// Independent clients can ignore all new keys and keep the same post.
		var base struct {
			Title, Description, Provider string
			Fields                       []models.EmbedField
			Thumbnail                    *models.EmbedMedia
			SourceURL                    string `json:"source_url"`
		}
		if err := json.Unmarshal(data, &base); err != nil || base.SourceURL != raw || base.Title != "Example (@demo)" ||
			base.Description != *card.Description || base.Provider != "X" || len(base.Fields) != 1 ||
			base.Thumbnail == nil || base.Thumbnail.MimeType == nil || base.Thumbnail.Width == nil || *base.Thumbnail.Width != 28 {
			t.Fatal("base embed contract lost content")
		}
		if err != nil || strings.Contains(string(data), "pbs.twimg.com") || strings.Contains(string(data), *card.Thumbnail.MediaSHA) || strings.Contains(string(data), "nested") {
			t.Fatal("private reference or nested quote escaped")
		}
	}
	if requests.Load() != 5 {
		t.Fatalf("wanted one metadata call, three photos and an avatar, got %d", requests.Load())
	}
}

func TestSocialGalleryTimeoutPreservesQuotedThumbnailAndAvatarRevision(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	ctx, cfg := testCtx(), config.LoadConfig()
	original, _ := url.Parse("https://x.com/demo/status/10999003")
	var timeout bool
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.fxtwitter.com" {
			return redditResponse(r, 200, `{"code":200,"status":{"text":"example",
                "author":{"name":"Author","avatar_url":"https://pbs.twimg.com/avatar"},
                "quote":{"author":{"name":"Quoted"},"text":"quoted","media":{"photos":[{"url":"https://pbs.twimg.com/photo"}]}}}}`), nil
		}
		if timeout {
			return nil, context.DeadlineExceeded
		}
		return redditResponse(r, 200, string(pngAvatarBytes(32, 16))), nil
	})
	resolve := func() models.Embed {
		fresh, err := fetchTwitterEmbed(ctx, cfg, original, "10999003")
		if err != nil {
			t.Fatal(err)
		}
		stored, err := storage.UpsertLinkEmbed(ctx, fresh)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	first := resolve()
	timeout = true
	kept := resolve()
	if !kept.Retained || !kept.Details.MediaFromQuote || !kept.FetchedAt.Equal(*first.FetchedAt) ||
		kept.Thumbnail == nil || kept.Author.Media == nil || kept.Pictures[0].ID != first.Pictures[0].ID {
		t.Fatal("timeout invalidated the quoted photo, author or revision")
	}
}

func TestRedditGalleryOnlyRetainedForTransientDocumentFailures(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	original, _ := url.Parse(redditTestPost)
	var status int
	client := redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "embed.reddit.com" {
			return redditResponse(r, status, ""), nil
		}
		return redditResponse(r, 200, `{"provider_name":"reddit","title":"Original title"}`), nil
	})
	for _, status = range []int{200, 503} {
		metadata, err := loadRedditMetadata(testCtx(), client, original)
		if err != nil || metadata.incompleteMedia != (status == 503) {
			t.Fatalf("incorrect gallery fallback for status %d: %v", status, err)
		}
	}
}

func TestSocialGalleryRetainsMediaOnlyOnTransientDownloadFailure(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	ctx, cfg := testCtx(), config.LoadConfig()
	original, _ := url.Parse("https://x.com/demo/status/10999002")
	var stage int
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "api.fxtwitter.com":
			if stage == 3 {
				return redditResponse(r, 200, `{"code":200,"status":{"text":"missing media"}}`), nil
			}
			if stage == 4 {
				return redditResponse(r, 200, `{"code":200,"status":{"text":"removed","media":{"photos":[]}}}`), nil
			}
			return redditResponse(r, 200, `{"code":200,"status":{"text":"example","media":{"photos":[
                {"url":"https://pbs.twimg.com/first"},{"url":"https://pbs.twimg.com/second"},
                {"url":"https://pbs.twimg.com/same-as-second"}]}}}`), nil
		case "pbs.twimg.com":
			if stage == 2 || stage == 1 && r.URL.Path == "/first" {
				return redditResponse(r, 503, ""), nil
			}
			width := 32
			if r.URL.Path == "/first" {
				width = 64
			}
			return redditResponse(r, 200, string(pngAvatarBytes(width, 16))), nil
		default:
			t.Error("unexpected host")
			return redditResponse(r, 404, ""), nil
		}
	})
	var first models.Embed
	for stage = 0; stage <= 4; stage++ {
		fresh, err := fetchTwitterEmbed(ctx, cfg, original, "10999002")
		if err != nil || fresh.IncompleteMedia != (stage >= 1 && stage <= 2) {
			t.Fatalf("refresh %d completeness: %v", stage, err)
		}
		stored, err := storage.UpsertLinkEmbed(ctx, fresh)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Retained != fresh.IncompleteMedia {
			t.Fatal("incorrect refresh notification")
		}
		if stage >= 3 {
			if len(stored.Pictures) != 0 || stored.Thumbnail != nil || *stored.Description == "example" {
				t.Fatal("confirmed removal ignored")
			}
			continue
		}
		if stage == 0 {
			first = stored
		}
		if !stored.FetchedAt.Equal(*first.FetchedAt) || len(stored.Pictures) != 2 || stored.Thumbnail == nil || *stored.Thumbnail.MediaSHA != first.Pictures[0].MediaSHA ||
			stored.Pictures[0].ID != first.Pictures[0].ID || stored.Pictures[1].ID != first.Pictures[1].ID {
			t.Fatalf("refresh %d lost cached media", stage)
		}
	}
}

func TestArticleMetadata(t *testing.T) {
	page, _ := url.Parse("https://example.org/post")
	body := []byte(`<meta property="og:url" content="https://github.com/demo/repo">
	<script type="application/ld+json">{"@graph":[{"@type":"Article","wordCount":401,"datePublished":"2025-01-01T12:34:00Z"}]}</script>`)
	var card models.Embed
	applyPageMetadata(&card, parseOpenGraph(body, page))
	if card.Details == nil || card.Details.ContentType != "article" || card.Details.WordCount != 401 || card.Details.PublishedAt == nil {
		t.Fatal("missing structured article data")
	}
}

func TestGitHubUsesOnlyPageAndGeneratedOpenGraphImage(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	requests := 0
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		requests++
		switch r.URL.Hostname() {
		case "github.com":
			return redditResponse(r, 200, `<meta property="og:title" content="Title"><meta property="og:description" content="Description"><meta property="og:image" content="https://opengraph.githubassets.com/example"><meta property="og:image:width" content="1"><script type="application/ld+json">{</script>`), nil
		case "opengraph.githubassets.com":
			return redditResponse(r, 200, string(pngAvatarBytes(1280, 640))), nil
		default:
			t.Fatalf("unexpected request to %s", r.URL.Hostname())
			return nil, nil
		}
	})
	user := newTestMessageUser(t)
	for _, path := range []string{"example/repo", "example/repo/issues/1", "example/repo/pull/2"} {
		card, _, err := GetOrCreateEmbed(testCtx(), user.ID, "https://github.com/"+path)
		if err != nil || card.FetchMethod != "opengraph" || card.Description == nil || *card.Description != "Description" ||
			card.Title == nil || *card.Title != "Title" || card.Thumbnail == nil || card.Thumbnail.Width == nil || card.Thumbnail.Height == nil || *card.Thumbnail.Width != 2*(*card.Thumbnail.Height) {
			t.Fatalf("lost page metadata or image: %v", err)
		}
	}
	if requests != 6 {
		t.Fatalf("got %d requests for three pages and their images", requests)
	}
}

func TestRedditGallery(t *testing.T) {
	reddit, _ := url.Parse(redditTestPost)
	target, _ := redditPostTarget(reddit)
	html := strings.Replace(redditHTML(`<img src="https://i.redd.it/unrelated.png">`), "<p>Olá", `<img src="https://i.redd.it/a.png"><img src="https://i.redd.it/b.png"><img src="https://example.org/tracker"><p>Olá`, 1)
	meta, err := parseRedditDocument([]byte(html), target)
	if err != nil || len(meta.photos) != 2 || meta.community != "test" {
		t.Fatalf("gallery not preserved: %v", err)
	}
}

func TestRedditGalleryUsesPageThumbnailWhenInlinePhotosFail(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	var requests atomic.Int32
	client := redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		if r.URL.Path == "/thumbnail" {
			return redditResponse(r, 200, string(pngAvatarBytes(32, 16))), nil
		}
		return redditResponse(r, 503, ""), nil
	})
	var card models.Embed
	photos := []cardPhoto{{url: "https://i.redd.it/failed"}}
	addCardPhotos(testCtx(), config.LoadConfig(), client, &card, photos, "https://i.redd.it/thumbnail")
	if card.Thumbnail == nil || !card.IncompleteMedia || requests.Load() != 2 {
		t.Fatal("lost distinct thumbnail")
	}
	card = models.Embed{}
	addCardPhotos(testCtx(), config.LoadConfig(), client, &card, photos, photos[0].url)
	if card.Thumbnail != nil || requests.Load() != 3 {
		t.Fatal("failed image attempted twice")
	}
}

func TestRedditGalleryRemovedImageIsNotTransient(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	client := redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		return redditResponse(r, http.StatusNotFound, ""), nil
	})
	var card models.Embed
	photos := []cardPhoto{{url: "https://i.redd.it/removed"}}
	addCardPhotos(testCtx(), config.LoadConfig(), client, &card, photos, "")
	if card.IncompleteMedia || len(card.Pictures) != 0 {
		t.Fatal("removed photo treated as a temporary failure")
	}
}

func TestSocialPosterIsNotAGalleryAndNumbersAreOptional(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://api.fxtwitter.com/2/status/9000001":
			return redditResponse(r, 200, `{"code":200,"status":{"text":"example","created_timestamp":"unknown",
 "media":{"videos":[{"url":"https://video.twimg.com/a.mp4","thumbnail_url":"https://pbs.twimg.com/thumb.png",
 "duration":"7.4","width":"640","height":false}]}}}`), nil
		case "https://pbs.twimg.com/thumb.png":
			return redditResponse(r, 200, string(pngAvatarBytes(24, 16))), nil
		default:
			t.Fatal("unexpected provider request")
			return nil, nil
		}
	})
	user := newTestMessageUser(t)
	card, _, err := GetOrCreateEmbed(testCtx(), user.ID, "https://x.com/demo/status/9000001")
	if err != nil || card.Thumbnail == nil || len(card.Pictures) != 0 || card.Video == nil || card.Video.Width == nil || *card.Video.Width != 640 || card.Video.Height != nil || card.Details.DurationSeconds != 8 || card.Details.PublishedAt != nil {
		t.Fatalf("video metadata regression: %v", err)
	}

}

func TestCardTrackDurationIsOptional(t *testing.T) {
	for raw, expected := range map[string]int{`"143"`: 143, `2.1`: 3, `"unknown"`: 0, `{}`: 0, `null`: 0, `-2`: 0, `1e100`: 0} {
		var result oembedResult
		if err := json.Unmarshal([]byte(`{"title":"sample","duration":`+raw+`}`), &result); err != nil || result.Title != "sample" || result.Duration.seconds() != expected {
			t.Fatalf("optional duration %s lost the track or had the wrong length", raw)
		}
	}
}
