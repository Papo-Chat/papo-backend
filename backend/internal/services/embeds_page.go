// Classify the requested page, never an arbitrary canonical URL declared in
// HTML. Article metadata is read from the document already in memory.
package services

import (
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/models"

	"golang.org/x/net/html"
)

func providerKind(page *url.URL, typ string) string {
	parts := strings.Split(strings.Trim(page.EscapedPath(), "/"), "/")
	switch normalizeHost(page.Hostname()) {
	case "open.spotify.com":
		if len(parts) > 2 && strings.HasPrefix(parts[0], "intl-") {
			parts = parts[1:]
		}
		if len(parts) == 2 && parts[0] == "track" && parts[1] != "" {
			return models.CardTrack
		}
	case "soundcloud.com":
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			switch parts[0] {
			case "discover", "search", "you", "charts", "stream", "stations":
				return models.CardGeneric
			}
			switch parts[1] {
			case "sets", "likes", "reposts", "tracks", "albums", "popular-tracks", "followers", "following", "comments":
				return models.CardGeneric
			}
			return models.CardTrack
		}
	case "youtube.com", "youtu.be":
		if youtubeEmbedURL(page) != "" {
			return models.CardVideo
		}
	}
	switch typ {
	case "video", "video.movie", "video.episode", "video.other", "video.tv_show":
		return models.CardVideo
	case "music.song":
		return models.CardTrack
	case "article":
		return models.CardArticle
	}
	return models.CardGeneric
}

func applyPageCard(embed *models.Embed, page *url.URL, meta openGraphMetadata) {
	embed.Kind = providerKind(page, meta.pageKind)
	d := models.EmbedDetails{Truncated: utf8.RuneCountInString(meta.description) > embedDescriptionMax}
	if meta.readingMinutes > 0 && embed.Kind == models.CardGeneric {
		embed.Kind = models.CardArticle
	}
	if embed.Kind == models.CardArticle {
		d.ReadingMinutes = meta.readingMinutes
		if t, err := time.Parse(time.RFC3339, meta.published); err == nil {
			d.PublishedAt = &t
		}
	}
	if (embed.Kind == models.CardTrack || embed.Kind == models.CardVideo) && meta.durationSeconds > 0 && meta.durationSeconds <= 86400 {
		d.DurationSeconds = meta.durationSeconds
	}
	if d.Truncated || d.ReadingMinutes > 0 || d.DurationSeconds > 0 || d.PublishedAt != nil {
		embed.Details = &d
	}
}

// A bounded schema.org article or its top-level graph. Ignore arbitrary
// scripts, recursive objects, and word counts for the page chrome.
func readArticleMetadata(n *html.Node, meta *openGraphMetadata) {
	if n.FirstChild == nil || len(n.FirstChild.Data) > 128<<10 || meta.readingMinutes != 0 {
		return
	}
	for _, attr := range n.Attr {
		if attr.Key != "type" || !strings.EqualFold(strings.TrimSpace(attr.Val), "application/ld+json") {
			continue
		}
		type article struct {
			Type      string      `json:"@type"`
			Count     json.Number `json:"wordCount"`
			Published string      `json:"datePublished"`
		}
		var doc struct {
			article
			Graph []article `json:"@graph"`
		}
		if json.Unmarshal([]byte(n.FirstChild.Data), &doc) != nil {
			return
		}
		for _, item := range append(doc.Graph, doc.article) {
			switch item.Type {
			case "Article", "NewsArticle", "BlogPosting", "TechArticle":
				if meta.pageKind == "" {
					meta.pageKind = "article"
				}
				if meta.published == "" {
					meta.published = item.Published
				}
				if count, err := strconv.Atoi(string(item.Count)); err == nil && count > 0 && count <= 1000000 {
					meta.readingMinutes = (count + 199) / 200
				}
				return
			}
		}
	}
}

// Optional provider numbers may be quoted, fractional or absent. A malformed
// measurement should never invalidate the rest of the provider response.
type providerNumber float64

func (n *providerNumber) UnmarshalJSON(data []byte) error {
	*n = 0
	v, err := strconv.ParseFloat(strings.Trim(string(data), `"`), 64)
	if err == nil && v > 0 && !math.IsInf(v, 0) {
		*n = providerNumber(v)
	}
	return nil
}

func (n providerNumber) seconds() int {
	if n <= 0 || n > 86400 {
		return 0
	}
	return int(math.Ceil(float64(n)))
}

func (n providerNumber) dimension() *int {
	if n <= 0 || n > 65535 || math.Trunc(float64(n)) != float64(n) {
		return nil
	}
	return intOrNil(int(n))
}
