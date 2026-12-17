// Shared boundaries for provider redirects, image sources and gallery downloads.
package services

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/utils"
)

func providerHTTPS(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}

// EN-US: Scope each operation before its first request and every redirect, retaining the safe transport.
// PT-BR: Restringe cada operação antes da primeira requisição e de cada redirect, mantendo o transporte seguro.
func scopedProviderClient(client *http.Client, allowed func(*url.URL) bool) *http.Client {
	scoped := *client
	scoped.Jar = nil
	originalCheck := client.CheckRedirect
	scoped.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !providerHTTPS(req.URL) || !allowed(req.URL) {
			return utils.ErrSSRFBlocked
		}
		if originalCheck != nil {
			return originalCheck(req, via)
		}
		return nil
	}
	return &scoped
}

func providerImage(raw, host string) bool {
	if raw == "" || len(raw) > embedURLMax {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && providerHTTPS(u) && u.Hostname() == host
}

// Reserve part of the crawl budget for the database write even if a later
// picture is slow. Image failures leave the text usable.
func pictureContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(4 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Add(-500*time.Millisecond).Before(deadline) {
		deadline = end.Add(-500 * time.Millisecond)
	}
	return context.WithDeadline(ctx, deadline)
}

type cardPhoto struct {
	url, alt string
}

func addCardPhotos(ctx context.Context, cfg *config.Config, client *http.Client, embed *models.Embed, photos []cardPhoto, fallback string) {
	if len(photos) == 0 && fallback != "" && len(fallback) <= embedURLMax && ctx.Err() == nil {
		if media, err := downloadEmbedImageWithClient(ctx, cfg, fallback, client); err == nil {
			embed.Thumbnail = media
		} else {
			// Provider errors can contain signed URLs. Keep only the error type.
			utils.Errorf("Embed: miniatura indisponível (%T)", err)
		}
		return
	}
	for _, photo := range photos {
		if ctx.Err() != nil {
			break
		}
		media, err := downloadEmbedImageWithClient(ctx, cfg, photo.url, client)
		if err != nil {
			continue
		}
		if embed.Thumbnail == nil {
			embed.Thumbnail = media
		}
		embed.Pictures = append(embed.Pictures, models.EmbedPicture{
			MediaSHA: *media.MediaSHA, MimeType: *media.MimeType, Width: media.Width, Height: media.Height,
			AltText: truncateRune(strings.TrimSpace(photo.alt), 1024),
		})
	}
}

func addPhoto(photos []cardPhoto, raw, alt string) []cardPhoto {
	if raw == "" || len(raw) > embedURLMax || len(photos) >= models.MaxEmbedPictures {
		return photos
	}
	for _, photo := range photos {
		if photo.url == raw {
			return photos
		}
	}
	return append(photos, cardPhoto{raw, alt})
}
