// X status metadata and media from the existing FxEmbed request.
package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/utils"
)

// Optional display metadata must not break the existing status response.
type providerText string

func (s *providerText) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		value = ""
	}
	*s = providerText(value)
	return nil
}

func postTime(status *fxTwitterStatus) *time.Time {
	if status.Timestamp > 0 && status.Timestamp < 253402300800 {
		t := time.Unix(int64(status.Timestamp), 0).UTC()
		return &t
	}
	for _, format := range []string{time.RFC3339, time.RubyDate} {
		if t, err := time.Parse(format, string(status.CreatedAt)); err == nil {
			return &t
		}
	}
	return nil
}

func postDetails(status *fxTwitterStatus) *models.EmbedDetails {
	d := &models.EmbedDetails{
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

func fetchTwitterEmbed(ctx context.Context, cfg *config.Config, original *url.URL, statusID string) (models.Embed, error) {
	endpoint := "https://api.fxtwitter.com/2/status/" + statusID
	if !acquireOutboundSlot() {
		return models.Embed{}, errors.New("semáforo outbound cheio")
	}
	client := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Host == "api.fxtwitter.com" })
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
	key, provider := original.String(), "X"
	d := postDetails(status)
	embed := models.Embed{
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
	if name := nullableText(truncateRune(strings.TrimSpace(status.Author.Name), embedAuthorNameMax)); name != nil {
		embed.Author = &models.EmbedAuthor{Name: name}
	}
	source := fxTwitterMediaSource(status)

	if videoURL := fxTwitterVideoURL(source); videoURL != "" {
		video := source.Media.Videos[0]
		mime := "video/mp4"
		embed.Video = &models.EmbedMedia{URL: &videoURL, MimeType: &mime, Width: video.Width.dimension(), Height: video.Height.dimension()}
		d.DurationSeconds = video.Duration.seconds()
	}
	mediaCtx, cancel := pictureContext(ctx)
	defer cancel()
	const cdn = "pbs.twimg.com"
	mediaClient := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Hostname() == cdn })
	var photos []cardPhoto
	for _, photo := range source.Media.Photos {
		if !providerImage(photo.URL, cdn) {
			embed.IncompleteMedia = true
			continue
		}
		photos = addPhoto(photos, photo.URL, string(photo.Alt))
		if embed.Video != nil || len(photos) == models.MaxEmbedPictures {
			break
		}
	}
	if embed.Video != nil && len(photos) > 0 {
		// Mixed posts use one poster. Neither client draws an album behind a player.
		addCardPhotos(mediaCtx, cfg, mediaClient, &embed, nil, photos[0].url)
	} else if len(source.Media.Photos) > 0 {
		addCardPhotos(mediaCtx, cfg, mediaClient, &embed, photos, "")
	} else {
		// Link cards and video posters are still ordinary preview thumbnails.
		addCardPhotos(mediaCtx, cfg, outboundHTTPClient(), &embed, nil, fxTwitterImageURL(source))
	}
	// An omitted media list does not explicitly clear an existing gallery.
	if source.Media.Photos == nil && embed.Video == nil && embed.Thumbnail == nil {
		embed.IncompleteMedia = true
	}
	if avatar := string(status.Author.Avatar); providerImage(avatar, cdn) && mediaCtx.Err() == nil {
		if media, err := downloadEmbedImageWithClient(mediaCtx, cfg, avatar, mediaClient); err == nil {
			if embed.Author == nil {
				embed.Author = &models.EmbedAuthor{}
			}
			embed.Author.Media = media
		}
	}
	d.MediaFromQuote = source != status && (embed.Thumbnail != nil || embed.Video != nil)
	return embed, nil
}
