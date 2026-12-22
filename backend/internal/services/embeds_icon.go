// Site branding from the same document as the preview. Never probe guessed paths.
package services

import (
	"context"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"

	"papo/internal/config"
	"papo/internal/models"
)

func declaredSiteIcon(n *html.Node, page *url.URL) string {
	if !providerHTTPS(page) || n.Parent == nil || n.Parent.Data != "head" {
		return ""
	}
	var rel, href, mime string
	for _, a := range n.Attr {
		switch a.Key {
		case "rel":
			rel = strings.ToLower(a.Val)
		case "href":
			href = strings.TrimSpace(a.Val)
		case "type":
			mime = strings.ToLower(strings.TrimSpace(a.Val))
		}
	}
	tokens := strings.Fields(rel)
	if !slices.Contains(tokens, "icon") && !slices.Contains(tokens, "apple-touch-icon") {
		return ""
	}
	if href == "" || len(href) > embedURLMax || strings.HasPrefix(href, "#") {
		return ""
	}
	u, err := page.Parse(href)
	if err != nil || !providerHTTPS(u) || !strings.EqualFold(u.Hostname(), page.Hostname()) {
		return ""
	}
	if mime != "" && !isProcessableImage(mime) {
		return ""
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".ico", ".svg", ".svgz":
		return ""
	}
	u.Fragment = ""
	return u.String()
}

// One small optional image, with the same robots, fetch and thumbnail rules
// as the poster. Keep time for the cache write when the icon server is slow.
func addSiteIcon(ctx context.Context, cfg *config.Config, embed *models.Embed, raw string, page *url.URL) {
	if raw == "" || !cfg.ThumbnailEnabled || !providerHTTPS(page) || !providerImage(raw, page.Hostname()) {
		return
	}
	budget, cancel := pictureContext(ctx)
	defer cancel()
	iconCtx, stop := context.WithTimeout(budget, 2*time.Second)
	defer stop()
	client := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool {
		return u.Hostname() == page.Hostname()
	})
	small := *cfg
	small.ThumbnailMaxDim = min(cfg.ThumbnailMaxDim, 128)
	small.GIFThumbnailMaxDim = min(cfg.GIFThumbnailMaxDim, 128)
	media, err := fetchEmbedImage(iconCtx, &small, raw, client, 256<<10)
	if err != nil {
		embed.IncompleteIcon = transientDownloadFailure(err)
		return
	}
	embed.SiteIcon = &models.EmbedPicture{
		MediaSHA: *media.MediaSHA, MimeType: *media.MimeType, Width: media.Width, Height: media.Height,
	}
}
