// Optional source metadata for link previews. Layout belongs to the client.
package models

import "time"

const MaxEmbedPictures = 8

// EmbedDetails holds provider data that has no equivalent in Embed.
type EmbedDetails struct {
	ContentType     string      `json:"content_type,omitempty"`
	AuthorHandle    string      `json:"author_handle,omitempty"`
	PublishedAt     *time.Time  `json:"published_at,omitempty"`
	Truncated       bool        `json:"truncated,omitempty"`
	Quote           *EmbedQuote `json:"quote,omitempty"`
	MediaFromQuote  bool        `json:"media_from_quote,omitempty"`
	DurationSeconds int         `json:"duration_seconds,omitempty"`
	WordCount       int         `json:"word_count,omitempty"`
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
