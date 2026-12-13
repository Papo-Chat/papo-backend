package services

import (
	"errors"
	"net/http"
	"testing"

	"papo/internal/models"
	"papo/internal/storage"
	"papo/internal/utils"
)

// TestOpenEmbedVideoSeparatesPermanentRefusalFromTransientFailure garante que
// uma recusa permanente da origem (ex.: video.twimg.com com 403 para vídeo
// restrito por região) vira ErrEmbedVideoRefused (404 no endpoint), enquanto
// 429, 5xx e falha de rede seguem como erro genérico (502). Nenhum caminho
// pode segurar o slot do semáforo de vídeo.
func TestOpenEmbedVideoSeparatesPermanentRefusalFromTransientFailure(t *testing.T) {
	ctx := testCtx()
	if err := cleanServers(ctx); err != nil {
		t.Fatal(err)
	}
	owner := newTestMessageUser(t)
	channel := newTestMessageChannel(t, &owner.ID)
	grantChannelPermission(t, channel, owner, models.ChannelPermission{ReadChannel: true})

	// Cache key fora do Reddit: o relay não tenta refresh antes de abrir o vídeo.
	key := "https://x.com/synthetic/status/1"
	videoURL := "https://video.twimg.com/ext_tw_video/1/pu/vid/720x1280/synthetic.mp4"
	mime := "video/mp4"
	embed, err := storage.UpsertLinkEmbed(ctx, models.Embed{
		SourceType:  embedSourceLink,
		FetchMethod: embedFetchOpenGraph,
		CacheKey:    &key,
		URL:         &key,
		Video:       &models.EmbedMedia{URL: &videoURL, MimeType: &mime},
	})
	if err != nil {
		t.Fatal(err)
	}
	message, err := storage.CreateMessage(ctx, channel.ID, owner.ID, "Synthetic video embed", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.AddMessageEmbeds(ctx, message.ID, []string{embed.ID}); err != nil {
		t.Fatal(err)
	}

	initEmbedVideoProxy()
	previous := embedVideoClient
	t.Cleanup(func() { embedVideoClient = previous })

	cases := []struct {
		name         string
		status       int
		networkError bool
		wantRefused  bool
	}{
		{name: "401 is permanent", status: http.StatusUnauthorized, wantRefused: true},
		{name: "403 is permanent", status: http.StatusForbidden, wantRefused: true},
		{name: "404 is permanent", status: http.StatusNotFound, wantRefused: true},
		{name: "410 is permanent", status: http.StatusGone, wantRefused: true},
		{name: "451 is permanent", status: http.StatusUnavailableForLegalReasons, wantRefused: true},
		{name: "429 stays transient", status: http.StatusTooManyRequests},
		{name: "500 stays transient", status: http.StatusInternalServerError},
		{name: "503 stays transient", status: http.StatusServiceUnavailable},
		{name: "network error stays transient", networkError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			embedVideoClient = &http.Client{Transport: redditTransport(func(r *http.Request) (*http.Response, error) {
				if tc.networkError {
					return nil, errors.New("synthetic network failure")
				}
				return redditResponse(r, tc.status, ""), nil
			})}

			response, release, err := OpenEmbedVideo(ctx, embed.ID, owner.ID, "")
			if response != nil || release != nil {
				t.Fatal("failed upstream answer returned a response or release func")
			}
			if got := errors.Is(err, ErrEmbedVideoRefused); got != tc.wantRefused {
				t.Fatalf("errors.Is(err, ErrEmbedVideoRefused) = %v, want %v (err=%v)", got, tc.wantRefused, err)
			}
			if errors.Is(err, ErrEmbedNotFound) {
				t.Fatalf("upstream failure reported as missing embed: %v", err)
			}
			// Um status transitório chega ao handler como *HTTPStatusError (502).
			var statusErr *utils.HTTPStatusError
			wantStatusErr := !tc.wantRefused && !tc.networkError
			if got := errors.As(err, &statusErr); got != wantStatusErr {
				t.Fatalf("errors.As(err, *HTTPStatusError) = %v, want %v (err=%v)", got, wantStatusErr, err)
			}
			if held := len(embedVideoSem); held != 0 {
				t.Fatalf("video semaphore still holds %d slot(s)", held)
			}
		})
	}
}
