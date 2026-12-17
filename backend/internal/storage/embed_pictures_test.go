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
		SourceType: "link", FetchMethod: "opengraph", CacheKey: &key,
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
	other := newTestMedia(t, []byte("other"))
	input.Pictures = append(input.Pictures, models.EmbedPicture{MediaSHA: other})
	second, err := UpsertLinkEmbed(ctx, input)
	if err != nil || second.Pictures[0].ID != first.Pictures[0].ID {
		t.Fatalf("unstable id: %v", err)
	}
	input.Pictures[0], input.Pictures[1] = input.Pictures[1], input.Pictures[0]
	reordered, err := UpsertLinkEmbed(ctx, input)
	if err != nil || reordered.Pictures[1].ID != first.Pictures[0].ID {
		t.Fatalf("reorder lost identity: %v", err)
	}
	repeated, err := UpsertLinkEmbed(ctx, input)
	if err != nil || repeated.Pictures[0].ID != reordered.Pictures[0].ID {
		t.Fatalf("unchanged picture invalidated: %v", err)
	}
	input.IncompleteMedia = true
	kept, err := UpsertLinkEmbed(ctx, input)
	if err != nil || !kept.Retained || !kept.FetchedAt.Equal(*repeated.FetchedAt) {
		t.Fatalf("unchanged refresh invalidated the media revision: %v", err)
	}
	input.Details.AuthorHandle = "partial"
	title := "edited"
	input.Title = &title
	input.Fields = []models.EmbedField{{Value: "edited quote"}}
	for _, subset := range [][]models.EmbedPicture{input.Pictures[:1], nil} {
		input.Pictures = subset
		kept, err := UpsertLinkEmbed(ctx, input)
		if err != nil || kept.Retained != (subset == nil) || *kept.Title != title || kept.Fields[0].Value != "edited quote" || kept.Details.AuthorHandle != "partial" || len(kept.Pictures) != 2 || kept.Pictures[1].ID != first.Pictures[0].ID {
			t.Fatalf("incomplete response replaced the gallery: %v", err)
		}
	}
	input.IncompleteMedia = false
	input.Pictures = []models.EmbedPicture{{MediaSHA: "missing"}}
	input.Details.AuthorHandle = "changed"
	if _, err := UpsertLinkEmbed(ctx, input); err == nil {
		t.Fatal("missing blob accepted")
	}
	list, err := ListEmbedsByMessageIDs(ctx, []string{message.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := list[message.ID][0]
	if got.Details.AuthorHandle != "partial" || got.Pictures[1].ID != first.Pictures[0].ID || got.Pictures[0].MimeType != "image/png" {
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
