// GitHub public links resolve through a single unauthenticated REST request.
// Neither credentials nor query parameters from the shared URL go to the API.
package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/utils"

	"golang.org/x/time/rate"
)

type githubTarget struct {
	kind, repository, endpoint string
	number                     int
}

// Leave headroom under the public per-IP quota. The existing URL cache is
// checked before this limiter, and ordinary Open Graph is still the fallback.
var githubBudget = rate.NewLimiter(rate.Every(75*time.Second), 6)
var githubPath = regexp.MustCompile(`^/([a-zA-Z0-9][a-zA-Z0-9-]{0,38})/([a-zA-Z0-9._-]{1,100})(?:/(issues|pull)/([1-9][0-9]{0,9}))?/?$`)

func githubLink(u *url.URL) (githubTarget, bool) {
	if u.Hostname() != "github.com" || u.User != nil || u.Port() != "" {
		return githubTarget{}, false
	}
	match := githubPath.FindStringSubmatch(u.EscapedPath())
	if match == nil || match[2] == "." || match[2] == ".." {
		return githubTarget{}, false
	}
	target := githubTarget{kind: models.CardRepository, repository: match[1] + "/" + match[2]}
	target.endpoint = "https://api.github.com/repos/" + target.repository
	if match[3] != "" {
		number, err := strconv.ParseInt(match[4], 10, 32)
		if err != nil {
			return githubTarget{}, false
		}
		target.number = int(number)
		if match[3] == "pull" {
			target.kind = models.CardPullRequest
			target.endpoint += "/pulls/" + match[4]
		} else {
			target.kind = models.CardIssue
			target.endpoint += "/issues/" + match[4]
		}
	}
	return target, true
}

type githubMetadata struct {
	FullName    string     `json:"full_name"`
	Description string     `json:"description"`
	Language    string     `json:"language"`
	Stars       *int       `json:"stargazers_count"`
	Updated     *time.Time `json:"updated_at"`
	License     struct {
		SPDX string `json:"spdx_id"`
	} `json:"license"`
	Owner struct {
		Avatar string `json:"avatar_url"`
	} `json:"owner"`
	Number   int        `json:"number"`
	Title    string     `json:"title"`
	State    string     `json:"state"`
	Draft    bool       `json:"draft"`
	MergedAt *time.Time `json:"merged_at"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
	Comments *int `json:"comments"`
	Labels   []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
}

func githubCard(key string, target githubTarget, data githubMetadata) (models.Embed, error) {
	provider := "GitHub"
	d := &models.EmbedDetails{Repository: target.repository, UpdatedAt: data.Updated}
	card := models.Embed{
		Kind:        target.kind,
		Details:     d,
		SourceType:  embedSourceLink,
		FetchMethod: embedFetchOpenGraph,
		CacheKey:    &key,
		URL:         &key,
		Provider:    &provider,
	}
	if target.kind == models.CardRepository {
		if !strings.EqualFold(data.FullName, target.repository) {
			return models.Embed{}, errors.New("unexpected repository")
		}
		d.Repository = data.FullName
		d.Language = truncateRune(data.Language, 64)
		d.Stars = data.Stars
		if data.License.SPDX != "NOASSERTION" {
			d.License = truncateRune(data.License.SPDX, 64)
		}
		card.Title = &data.FullName
		card.Description = nullableText(truncateRune(data.Description, embedDescriptionMax))
		d.Truncated = utf8.RuneCountInString(data.Description) > embedDescriptionMax
		return card, nil
	}
	if data.Number != target.number || data.Title == "" || (data.State != "open" && data.State != "closed") {
		return models.Embed{}, errors.New("unexpected issue or pull request")
	}
	if data.PullRequest != nil {
		card.Kind = models.CardPullRequest
		data.MergedAt = data.PullRequest.MergedAt
	}
	d.Number = data.Number
	d.State = data.State
	if card.Kind == models.CardPullRequest {
		if data.MergedAt != nil {
			d.State = "merged"
		} else if data.Draft && data.State == "open" {
			d.State = "draft"
		}
	}
	card.Title = nullableText(truncateRune(data.Title, embedTitleMax))
	if data.User.Login != "" {
		card.Author = &models.EmbedAuthor{Name: nullableText(truncateRune(data.User.Login, embedAuthorNameMax))}
	}
	d.Comments = data.Comments
	for _, label := range data.Labels {
		if name := strings.TrimSpace(label.Name); name != "" {
			d.Labels = append(d.Labels, truncateRune(name, 64))
		}
		if len(d.Labels) == 16 {
			break
		}
	}
	return card, nil
}

func fetchGitHubCard(ctx context.Context, cfg *config.Config, key string, target githubTarget) (models.Embed, error) {
	if !githubBudget.Allow() || !acquireOutboundSlot() {
		return models.Embed{}, errors.New("GitHub preview budget exhausted")
	}
	apiCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Host == "api.github.com" })
	body, _, err := utils.SafeFetch(apiCtx, client, 1<<20, target.endpoint)
	releaseOutboundSlot()
	if err != nil {
		return models.Embed{}, err
	}
	var data githubMetadata
	if err := json.Unmarshal(body, &data); err != nil {
		return models.Embed{}, err
	}
	card, err := githubCard(key, target, data)
	if err != nil {
		return models.Embed{}, err
	}
	if card.Kind == models.CardRepository && providerImage(data.Owner.Avatar, "avatars.githubusercontent.com") {
		mediaCtx, stop := pictureContext(ctx)
		defer stop()
		mediaClient := scopedProviderClient(outboundHTTPClient(), func(u *url.URL) bool { return u.Hostname() == "avatars.githubusercontent.com" })
		if image, err := downloadEmbedImageWithClient(mediaCtx, cfg, data.Owner.Avatar, mediaClient); err == nil {
			card.Thumbnail = image
		}
	}
	return card, nil
}
