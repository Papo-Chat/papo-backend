// Optional server-resolved card data. Legacy titles, thumbnails, and fields
// remain independently usable by clients that do not understand card kinds.
package models

import "time"

const (
	CardGeneric      = "generic"
	CardPost         = "post"
	CardCommunity    = "community_post"
	CardRepository   = "repository"
	CardIssue        = "issue"
	CardPullRequest  = "pull_request"
	CardTrack        = "track"
	CardVideo        = "video"
	CardArticle      = "article"
	MaxEmbedPictures = 8
)

// EmbedDetails contains only selected metadata, never raw provider responses.
// Pointers distinguish zero counts from unavailable data.
type EmbedDetails struct {
	AuthorName      string      `json:"author_name,omitempty"`
	AuthorHandle    string      `json:"author_handle,omitempty"`
	PublishedAt     *time.Time  `json:"published_at,omitempty"`
	Truncated       bool        `json:"truncated,omitempty"`
	Quote           *EmbedQuote `json:"quote,omitempty"`
	MediaFromQuote  bool        `json:"media_from_quote,omitempty"`
	Community       string      `json:"community,omitempty"`
	DurationSeconds int         `json:"duration_seconds,omitempty"`
	ReadingMinutes  int         `json:"reading_minutes,omitempty"`
	Repository      string      `json:"repository,omitempty"`
	Language        string      `json:"language,omitempty"`
	Stars           *int        `json:"stars,omitempty"`
	License         string      `json:"license,omitempty"`
	UpdatedAt       *time.Time  `json:"updated_at,omitempty"`
	Number          int         `json:"number,omitempty"`
	State           string      `json:"state,omitempty"`
	Comments        *int        `json:"comments,omitempty"`
	Labels          []string    `json:"labels,omitempty"`
}

// EmbedQuote is deliberately non-recursive.
type EmbedQuote struct {
	AuthorName   string     `json:"author_name,omitempty"`
	AuthorHandle string     `json:"author_handle,omitempty"`
	Text         string     `json:"text,omitempty"`
	Truncated    bool       `json:"truncated,omitempty"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
}

// EmbedPicture is one available image in source order. Its ID is scoped to
// the embed and is the only public identifier for the authenticated relay.
type EmbedPicture struct {
	ID       string `json:"id"`
	Width    *int   `json:"width,omitempty"`
	Height   *int   `json:"height,omitempty"`
	MimeType string `json:"mime_type"`
	AltText  string `json:"alt_text,omitempty"`
	MediaSHA string `json:"-"`
}
