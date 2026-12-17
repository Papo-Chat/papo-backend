// Shared boundaries for provider redirects, image sources and gallery downloads.
package services

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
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

var errOutboundBusy = errors.New("semáforo outbound cheio")

// Missing or disallowed images are not retryable. Keep the last good media
// only when a download was interrupted or the server may recover.
func transientDownloadFailure(err error) bool {
	var status *utils.HTTPStatusError
	if errors.As(err, &status) {
		return status.Status == http.StatusRequestTimeout || status.Status == http.StatusTooManyRequests || status.Status >= 500
	}
	var dns *net.DNSError
	if errors.Is(err, utils.ErrSSRFBlocked) || errors.As(err, &dns) && dns.IsNotFound {
		return false
	}
	var network *net.OpError
	var timeout net.Error
	return errors.Is(err, errOutboundBusy) || errors.Is(err, context.Canceled) ||
		errors.As(err, &network) || errors.As(err, &dns) || errors.As(err, &timeout) && timeout.Timeout()
}

func addCardPhotos(ctx context.Context, cfg *config.Config, client *http.Client, embed *models.Embed, photos []cardPhoto, fallback string) {
	if len(photos) > 0 {
		downloadCardPhotos(ctx, cfg, client, embed, photos)
	}
	if embed.Thumbnail != nil || fallback == "" || len(photos) >= models.MaxEmbedPictures {
		return
	}
	for _, photo := range photos {
		if photo.url == fallback {
			return
		}
	}
	if len(fallback) > embedURLMax {
		return
	}
	media, err := downloadEmbedImageWithClient(ctx, cfg, fallback, client)
	if err != nil {
		embed.IncompleteMedia = embed.IncompleteMedia || transientDownloadFailure(err)
		return
	}
	embed.Thumbnail = media
}

func downloadCardPhotos(ctx context.Context, cfg *config.Config, client *http.Client, embed *models.Embed, photos []cardPhoto) {
	// A pair of workers shares the crawl deadline and existing outbound
	// semaphore. Only the caller mutates the embed, in provider order.
	results := make([]*models.EmbedMedia, len(photos))
	failures := make([]error, len(photos))
	var workers sync.WaitGroup
	const parallel = 2
	for start := 0; start < min(parallel, len(photos)); start++ {
		workers.Go(func() {
			for i := start; i < len(photos); i += parallel {
				results[i], failures[i] = downloadEmbedImageWithClient(ctx, cfg, photos[i].url, client)
			}
		})
	}
	workers.Wait()
	seen := make(map[string]bool, len(photos))
	for i, media := range results {
		if media == nil {
			embed.IncompleteMedia = embed.IncompleteMedia || transientDownloadFailure(failures[i])
			continue
		}
		if seen[*media.MediaSHA] {
			continue
		}
		seen[*media.MediaSHA] = true
		if embed.Thumbnail == nil {
			embed.Thumbnail = media
		}
		embed.Pictures = append(embed.Pictures, models.EmbedPicture{
			MediaSHA: *media.MediaSHA, MimeType: *media.MimeType, Width: media.Width, Height: media.Height,
			AltText: truncateRune(strings.TrimSpace(photos[i].alt), 1024),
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
