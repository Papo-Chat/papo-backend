// Optional source metadata from the document already fetched for Open Graph.
package services

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/models"

	"golang.org/x/net/html"
)

func applyPageMetadata(embed *models.Embed, meta openGraphMetadata) {
	d := models.EmbedDetails{
		ContentType: truncateRune(meta.pageKind, 64),
		WordCount:   meta.wordCount,
		Truncated:   utf8.RuneCountInString(meta.description) > embedDescriptionMax,
	}
	if meta.article && (d.ContentType == "" || d.ContentType == "website") {
		d.ContentType = "article"
	}
	if t, err := time.Parse(time.RFC3339, meta.published); err == nil {
		d.PublishedAt = &t
	}
	if meta.durationSeconds > 0 && meta.durationSeconds <= 86400 {
		d.DurationSeconds = meta.durationSeconds
	}
	if d != (models.EmbedDetails{}) {
		embed.Details = &d
	}
}

// A bounded schema.org article or its top-level graph. Ignore arbitrary
// scripts, recursive objects, and word counts for the page chrome.
func readArticleMetadata(n *html.Node, meta *openGraphMetadata) {
	if n.FirstChild == nil || len(n.FirstChild.Data) > 128<<10 || meta.wordCount != 0 {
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
				meta.article = true
				if meta.published == "" {
					meta.published = item.Published
				}
				if count, err := strconv.Atoi(string(item.Count)); err == nil && count > 0 && count <= 1000000 {
					meta.wordCount = count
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
