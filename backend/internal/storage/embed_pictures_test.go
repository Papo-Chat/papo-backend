// Gallery identities, media retention and transactional replacement.
package storage

import (
	"testing"

	"papo/internal/models"
)

func TestCardGalleryReplacesOnlyOnSuccessfulRefresh(t *testing.T) {
	ctx := testCtx()
	user := newTestUser(t)
	newTestServer(t, nil)
	channel := newTestChannel(t)
	message, err := CreateMessage(ctx, channel.ID, user.ID, "m", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	hash := newTestMedia(t, []byte("gallery-only"))
	key := "https://example.org/gallery"
	input := models.Embed{
		Kind: models.CardPost, SourceType: "link", FetchMethod: "opengraph", CacheKey: &key,
		Details:  &models.EmbedDetails{AuthorHandle: "demo"},
		Pictures: []models.EmbedPicture{{MediaSHA: hash, AltText: "one"}},
	}
	first, err := UpsertLinkEmbed(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := AddMessageEmbeds(ctx, message.ID, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	if held, err := MediaIsReferenced(ctx, hash); err != nil || !held {
		t.Fatal("gallery blob unprotected")
	}
	input.Pictures[0].MediaSHA = "missing"
	input.Details.AuthorHandle = "changed"
	if _, err := UpsertLinkEmbed(ctx, input); err == nil {
		t.Fatal("missing blob accepted")
	}
	list, err := ListEmbedsByMessageIDs(ctx, []string{message.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := list[message.ID][0]
	if got.Details.AuthorHandle != "demo" || got.Pictures[0].ID != first.Pictures[0].ID || got.Pictures[0].MimeType != "image/png" {
		t.Fatal("failed refresh leaked into timeline")
	}
	input.Pictures = nil
	input.Details = nil
	if _, err := UpsertLinkEmbed(ctx, input); err != nil {
		t.Fatal(err)
	}
	cached, err := GetEmbedByID(ctx, first.ID)
	if err != nil || cached.Details != nil || len(cached.Pictures) != 0 {
		t.Fatal("obsolete preview data retained")
	}
	if held, err := MediaIsReferenced(ctx, hash); err != nil || held {
		t.Fatal("obsolete blob pinned")
	}
}
