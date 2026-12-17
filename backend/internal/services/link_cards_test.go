// Provider fixtures exercise the production fetch, storage and cache without contacting a site.
package services

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/time/rate"
	"papo/internal/models"
)

func TestSocialGalleryPreservesQuotesAndLegacyPreview(t *testing.T) {
	t.Setenv("ROBOTS_ENABLED", "false")
	requests := 0
	const raw = "https://x.com/demo/status/10999001"
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		requests++
		switch r.URL.String() {
		case "https://api.fxtwitter.com/2/status/10999001":
			return redditResponse(r, 200, `{"code":200,"status":{
				"created_timestamp":1700000000,"text":"`+strings.Repeat("界", 4193)+`",
				"author":{"name":"Example","screen_name":"demo","avatar_url":"https://pbs.twimg.com/a.png"},
				"media":{"photos":[{"url":"https://pbs.twimg.com/1.png","altText":"first"},
					{"url":"https://pbs.twimg.com/bad.png"},{"url":"https://pbs.twimg.com/1.png"},
					{"url":"https://pbs.twimg.com/2.png","altText":"last"}]},
				"quote":{"author":{"screen_name":"example"},"text":"`+strings.Repeat("a", 1025)+`","quote":{"text":"nested"}}
			}}`), nil
		case "https://pbs.twimg.com/a.png", "https://pbs.twimg.com/1.png", "https://pbs.twimg.com/2.png":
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
		if err != nil || changed != fresh || card.Kind != models.CardPost || card.Details == nil {
			t.Fatalf("post resolution changed=%v err=%v", changed, err)
		}
		d := card.Details
		if d.AuthorHandle != "demo" || d.AuthorName != "Example" || d.PublishedAt == nil || d.PublishedAt.Unix() != 1700000000 || !d.Truncated {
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
		if err != nil || strings.Contains(string(data), "pbs.twimg.com") || strings.Contains(string(data), *card.Thumbnail.MediaSHA) || strings.Contains(string(data), "nested") {
			t.Fatal("private reference or nested quote escaped")
		}
	}
	if requests != 5 {
		t.Fatalf("wanted one metadata call, three photos and an avatar, got %d", requests)
	}
}

func TestCardKindsAndMetadata(t *testing.T) {
	for _, tc := range []struct{ path, kind string }{
		{"https://open.spotify.com/track/123", "track"},
		{"https://open.spotify.com/album/123", "generic"},
		{"https://soundcloud.com/artist/title", "track"},
		{"https://soundcloud.com/artist/sets", "generic"},
		{"https://soundcloud.com/artist/likes", "generic"},
		{"https://youtu.be/abcdefghijk", "video"},
		{"https://youtube.com.example.org/watch?v=abcdefghijk", "generic"},
		{"https://open.spotify.com.example.org/track/123", "generic"},
	} {
		u, _ := url.Parse(tc.path)
		if kind := providerKind(u, ""); kind != tc.kind {
			t.Errorf("kind=%s want %s", kind, tc.kind)
		}
	}
	page, _ := url.Parse("https://example.org/post")
	body := []byte(`<meta property="og:url" content="https://github.com/demo/repo">
	<script type="application/ld+json">{"@graph":[{"@type":"Article","wordCount":401,"datePublished":"2025-01-01T12:34:00Z"}]}</script>`)
	var card models.Embed
	applyPageCard(&card, page, parseOpenGraph(body, page))
	if card.Kind != "article" || card.Details == nil || card.Details.ReadingMinutes != 3 || card.Details.PublishedAt == nil {
		t.Fatal("missing structured article data")
	}
}

func TestPublicGitHubCardsAndFallback(t *testing.T) {
	old := githubBudget
	githubBudget = rate.NewLimiter(rate.Inf, 1)
	t.Cleanup(func() { githubBudget = old })
	t.Setenv("ROBOTS_ENABLED", "false")
	requests := 0
	redditClientFixture(t, func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.RawQuery != "" {
			t.Fatal("query forwarded to provider API")
		}
		switch r.URL.Host + r.URL.Path {
		case "api.github.com/repos/test/repo":
			return redditResponse(r, 200, `{"full_name":"test/repo","language":"Go","stargazers_count":0,"license":{"spdx_id":"MIT"}}`), nil
		case "api.github.com/repos/test/repo/pulls/2":
			return redditResponse(r, 200, `{"number":2,"title":"Change","state":"closed","merged_at":"2026-01-01T00:00:00Z","labels":[{"name":"test"}],"comments":0}`), nil
		case "api.github.com/repos/test/repo/issues/3":
			return redditResponse(r, 200, `{"number":3,"title":"Issue","state":"open","comments":4}`), nil
		case "api.github.com/repos/test/limited":
			return redditResponse(r, 429, ""), nil
		case "github.com/test/limited":
			return redditResponse(r, 200, `<title>Fallback</title>`), nil
		default:
			t.Fatal("unexpected GitHub request")
			return nil, nil
		}
	})
	user := newTestMessageUser(t)
	for path, kind := range map[string]string{"repo?view=readme": "repository", "repo/pull/2": "pull_request", "repo/issues/3": "issue", "limited": "generic"} {
		raw := "https://github.com/test/" + path
		card, _, err := GetOrCreateEmbed(testCtx(), user.ID, raw)
		if err != nil || card.Kind != kind {
			t.Fatalf("expected %s got %s err=%v", kind, card.Kind, err)
		}
		d := card.Details
		switch kind {
		case "repository":
			if d.Stars == nil || *d.Stars != 0 || d.Language != "Go" || d.License != "MIT" {
				t.Fatal("repository metadata lost")
			}
		case "issue":
			if d.State != "open" || *d.Comments != 4 {
				t.Fatal("issue metadata lost")
			}
		case "pull_request":
			if d.State != "merged" || d.Labels[0] != "test" || *d.Comments != 0 {
				t.Fatal("PR metadata lost")
			}
		case "generic":
			if *card.Title != "Fallback" {
				t.Fatal("no Open Graph fallback")
			}
		}
	}
	if requests != 5 {
		t.Fatalf("unexpected request count %d", requests)
	}
}

func TestSocialTargetsAndRedditGallery(t *testing.T) {
	for _, raw := range []string{"https://github.com.evil.test/a/b", "https://github.com/a/..", "https://github.com/a/b/issues/1/more", "https://github.com/a/b/pull/0", "https://bsky.app/profile/../post/a", "https://bsky.app/profile/user/post/a%2Fb"} {
		u, _ := url.Parse(raw)
		if _, ok := githubLink(u); ok || blueskyEndpoint(u) != "" {
			t.Fatal("invalid target classified")
		}
	}
	u, _ := url.Parse("https://bsky.app/profile/example.test/post/abc?view=1")
	if blueskyEndpoint(u) != "https://api.fxbsky.app/2/status/example.test/abc" {
		t.Fatal("wrong Bluesky endpoint")
	}
	reddit, _ := url.Parse(redditTestPost)
	target, _ := redditPostTarget(reddit)
	html := strings.Replace(redditHTML(`<img src="https://i.redd.it/unrelated.png">`), "<p>Olá", `<img src="https://i.redd.it/a.png"><img src="https://i.redd.it/b.png"><img src="https://example.org/tracker"><p>Olá`, 1)
	meta, err := parseRedditDocument([]byte(html), target)
	if err != nil || len(meta.photos) != 2 || meta.community != "test" {
		t.Fatalf("gallery not preserved: %v", err)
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
		case "https://api.fxbsky.app/2/status/example.test/postid":
			return redditResponse(r, 200, `{"code":200,"status":{"author":{"screen_name":"example.test","avatar_url":"https://cdn.bsky.app.example.org/invalid"},"quote":{"text":"quote","media":{"photos":[{"url":"https://example.org/invalid"},{"url":"https://cdn.bsky.app/photo"}]}}}}`), nil
		case "https://cdn.bsky.app/photo":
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
	post, _, err := GetOrCreateEmbed(testCtx(), user.ID, "https://bsky.app/profile/example.test/post/postid")
	if err != nil || post.Kind != models.CardPost || post.Details == nil || !post.Details.MediaFromQuote || len(post.Pictures) != 1 || post.Author != nil {
		t.Fatalf("Bluesky quote gallery regression: %v", err)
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
