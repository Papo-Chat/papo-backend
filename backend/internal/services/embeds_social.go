// X and Bluesky use the same FxEmbed v2 status envelope. Keep the original
// title/fields for older clients and preserve the structure for new readers.
package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/utils"
)

var blueskyPath = regexp.MustCompile(`^/profile/([a-zA-Z0-9][a-zA-Z0-9.:-]{0,252})/post/([a-zA-Z0-9_-]{1,64})/?$`)

func blueskyEndpoint(u *url.URL) string {
	if u.Hostname() != "bsky.app" || u.User != nil || u.Port() != "" {
		return ""
	}
	parts := blueskyPath.FindStringSubmatch(u.EscapedPath())
	if parts == nil {
		return ""
	}
	return "https://api.fxbsky.app/2/status/" + parts[1] + "/" + parts[2]
}

func postTime(status *fxTwitterStatus) *time.Time {
	if status.Timestamp > 0 && status.Timestamp < 253402300800 {
		t := time.Unix(int64(status.Timestamp), 0).UTC()
		return &t
	}
	for _, format := range []string{time.RFC3339, time.RubyDate} {
		if t, err := time.Parse(format, status.CreatedAt); err == nil {
			return &t
		}
	}
	return nil
}

func postDetails(status *fxTwitterStatus) *models.EmbedDetails {
	d := &models.EmbedDetails{
		AuthorName:   truncateRune(strings.TrimSpace(status.Author.Name), embedAuthorNameMax),
		AuthorHandle: truncateRune(strings.TrimSpace(status.Author.ScreenName), embedAuthorNameMax),
		PublishedAt:  postTime(status),
		Truncated:    utf8.RuneCountInString(strings.TrimSpace(status.Text)) > embedDescriptionMax,
	}
	if quote := status.Quote; quote != nil && (fxTwitterAuthorLabel(quote.Author) != "" || strings.TrimSpace(quote.Text) != "") {
		text := strings.TrimSpace(quote.Text)
		d.Quote = &models.EmbedQuote{
			AuthorName:   truncateRune(strings.TrimSpace(quote.Author.Name), embedAuthorNameMax),
			AuthorHandle: truncateRune(strings.TrimSpace(quote.Author.ScreenName), embedAuthorNameMax),
			Text:         truncateRune(text, embedDescriptionMax),
			Truncated:    utf8.RuneCountInString(text) > embedDescriptionMax,
			PublishedAt:  postTime(quote),
		}
	}
	return d
}

func fetchSocialEmbed(ctx context.Context, cfg *config.Config, original *url.URL, endpoint, provider string) (models.Embed, error) {
	api, err := url.Parse(endpoint)
	if err != nil {
		return models.Embed{}, err
	}
	if !acquireOutboundSlot() {
		return models.Embed{}, errors.New("semáforo outbound cheio")
	}
	client := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Host == api.Host })
	body, _, err := utils.SafeFetch(ctx, client, 2<<20, endpoint)
	releaseOutboundSlot()
	if err != nil {
		return models.Embed{}, err
	}
	var payload fxTwitterStatusResponse
	if err := json.Unmarshal(body, &payload); err != nil {
		return models.Embed{}, err
	}
	status := payload.Status
	if payload.Code != http.StatusOK || status == nil || status.Type == "tombstone" {
		return models.Embed{}, errors.New("FxEmbed: status indisponível")
	}
	key := original.String()
	d := postDetails(status)
	embed := models.Embed{
		Kind:        models.CardPost,
		Details:     d,
		SourceType:  embedSourceLink,
		FetchMethod: embedFetchOpenGraph,
		CacheKey:    &key,
		URL:         &key,
		Provider:    &provider,
		Title:       nullableText(truncateRune(fxTwitterAuthorLabel(status.Author), embedTitleMax)),
		Description: nullableText(truncateRune(strings.TrimSpace(status.Text), embedDescriptionMax)),
		Fields:      fxTwitterQuoteFields(status.Quote),
	}
	source := fxTwitterMediaSource(status)

	if videoURL := fxTwitterVideoURL(source); videoURL != "" && provider == "X" {
		video := source.Media.Videos[0]
		mime := "video/mp4"
		embed.Video = &models.EmbedMedia{URL: &videoURL, MimeType: &mime, Width: video.Width.dimension(), Height: video.Height.dimension()}
		d.DurationSeconds = video.Duration.seconds()
	}
	mediaCtx, cancel := pictureContext(ctx)
	defer cancel()
	cdn := "pbs.twimg.com"
	if provider == "Bluesky" {
		cdn = "cdn.bsky.app"
	}
	mediaClient := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Hostname() == cdn })
	var photos []cardPhoto
	for _, photo := range source.Media.Photos {
		if !providerImage(photo.URL, cdn) {
			continue
		}
		photos = addPhoto(photos, photo.URL, photo.Alt)
		if len(photos) == models.MaxEmbedPictures {
			break
		}
	}
	if len(source.Media.Photos) > 0 {
		addCardPhotos(mediaCtx, cfg, mediaClient, &embed, photos, "")
	} else {
		// Link cards and video posters are still ordinary preview thumbnails.
		addCardPhotos(mediaCtx, cfg, outboundHTTPClient(), &embed, nil, fxTwitterImageURL(source))
	}
	if avatar := status.Author.Avatar; providerImage(avatar, cdn) && mediaCtx.Err() == nil {
		if media, err := downloadEmbedImageWithClient(mediaCtx, cfg, avatar, mediaClient); err == nil {
			embed.Author = &models.EmbedAuthor{Media: media}
		}
	}
	d.MediaFromQuote = source != status && (embed.Thumbnail != nil || embed.Video != nil)
	return embed, nil
}
