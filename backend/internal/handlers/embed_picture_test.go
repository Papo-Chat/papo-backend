// A gallery picture is accessible only through its owning, readable embed.
package handlers

import (
	"bytes"
	"net/http"
	"testing"

	"papo/internal/models"
	"papo/internal/storage"
)

func TestGalleryPictureRequiresReadableParent(t *testing.T) {
	e := newApp()
	owner, token := registerAndLogin(t, e)
	_, other := registerAndLogin(t, e)
	createServerFor(t, owner)
	channel := createChannelFor(t, "chn_"+randHex(4))
	data := pngAvatarBytes(16, 12)
	key := "https://example.org/" + randHex(8)
	input := models.Embed{
		SourceType:  "link",
		FetchMethod: "opengraph",
		CacheKey:    &key,
		URL:         &key,
		Pictures:    []models.EmbedPicture{{MediaSHA: newTestMediaHash(t, data)}},
	}
	input.SiteIcon = &models.EmbedPicture{MediaSHA: input.Pictures[0].MediaSHA}
	card := newEmbedRoute(t, e, channel.ID, token, input)
	path := "/embeds/" + card.ID + "/pictures/" + card.Pictures[0].ID
	closeChannelRoute(t, e, channel.ID, token)
	icon := "/embeds/" + card.ID + "/pictures/" + card.SiteIcon.ID
	if got := do(t, e, http.MethodGet, icon, nil, authCookie(other)); got.Code != 404 {
		t.Fatalf("non-reader got icon status %d", got.Code)
	}
	if got := do(t, e, http.MethodGet, icon, nil, authCookie(token)); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), data) {
		t.Fatalf("reader got icon status %d", got.Code)
	}
	if got := do(t, e, http.MethodGet, path, nil, nil); got.Code != 401 {
		t.Fatalf("anonymous got %d", got.Code)
	}
	if got := do(t, e, http.MethodGet, path, nil, authCookie(other)); got.Code != 404 {
		t.Fatalf("non-reader got %d", got.Code)
	}
	if got := do(t, e, http.MethodGet, path, nil, authCookie(token)); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), data) || got.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("reader got %d", got.Code)
	}
	wrong := newEmbedWithImageRoute(t, e, channel.ID, token)
	if got := do(t, e, http.MethodGet, "/embeds/"+wrong.ID+"/pictures/"+card.Pictures[0].ID, nil, authCookie(token)); got.Code != 404 {
		t.Fatal("cross-embed picture request succeeded")
	}

	public := createChannelFor(t, "chn_"+randHex(4))
	message, err := storage.CreateMessage(t.Context(), public.ID, owner, "m", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.AddMessageEmbeds(t.Context(), message.ID, []string{card.ID}); err != nil {
		t.Fatal(err)
	}
	if got := do(t, e, http.MethodGet, path, nil, authCookie(other)); got.Code != 200 {
		t.Fatalf("reader of second channel got %d", got.Code)
	}

	input.Pictures = nil
	refreshed, err := storage.UpsertLinkEmbed(t.Context(), input)
	if err != nil || refreshed.ID != card.ID {
		t.Fatalf("refresh failed: %v", err)
	}
	if got := do(t, e, http.MethodGet, path, nil, authCookie(token)); got.Code != 404 {
		t.Fatalf("a stale picture reference got %d", got.Code)
	}
}
