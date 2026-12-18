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

func TestSiteIconIsIndependentOfGallery(t *testing.T) {
	ctx := testCtx()
	user := newTestUser(t)
	newTestServer(t, nil)
	channel := newTestChannel(t)
	message, err := CreateMessage(ctx, channel.ID, user.ID, "m", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	key := "https://example.org/icon"
	hash := newTestMedia(t, []byte("site icon"))
	input := models.Embed{SourceType: "link", FetchMethod: "opengraph", CacheKey: &key,
		SiteIcon: &models.EmbedPicture{MediaSHA: hash}}
	first, err := UpsertLinkEmbed(ctx, input)
	if err != nil || first.SiteIcon == nil || first.SiteIcon.ID == "" {
		t.Fatalf("missing icon: %v", err)
	}
	if err := AddMessageEmbeds(ctx, message.ID, []string{first.ID}); err != nil {
		t.Fatal(err)
	}
	list, err := ListEmbedsByMessageIDs(ctx, []string{message.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := list[message.ID][0]
	if len(got.Pictures) != 0 || got.SiteIcon == nil || got.SiteIcon.ID != first.SiteIcon.ID || got.SiteIcon.MimeType != "image/png" {
		t.Fatal("icon not preserved independently on timeline")
	}
	refreshed, err := UpsertLinkEmbed(ctx, input)
	if err != nil || refreshed.SiteIcon == nil || refreshed.SiteIcon.ID != first.SiteIcon.ID {
		t.Fatalf("unchanged icon lost identity: %v", err)
	}
	input.SiteIcon = nil
	input.IncompleteIcon = true
	retained, err := UpsertLinkEmbed(ctx, input)
	if err != nil || !retained.Retained || retained.SiteIcon == nil || retained.SiteIcon.ID != first.SiteIcon.ID {
		t.Fatalf("temporary icon failure changed a cached preview: %v", err)
	}
	input.Pictures = []models.EmbedPicture{{MediaSHA: hash}}
	kept, err := UpsertLinkEmbed(ctx, input)
	if err != nil || kept.SiteIcon == nil || kept.SiteIcon.ID != first.SiteIcon.ID || kept.Pictures[0].ID == first.SiteIcon.ID {
		t.Fatalf("transient failure lost icon or aliased the gallery: %v", err)
	}
	input.IncompleteIcon = false
	input.SiteIcon = &models.EmbedPicture{MediaSHA: newTestMedia(t, []byte("new icon"))}
	changed, err := UpsertLinkEmbed(ctx, input)
	if err != nil || changed.SiteIcon == nil || changed.SiteIcon.ID == first.SiteIcon.ID || changed.Pictures[0].ID != kept.Pictures[0].ID {
		t.Fatalf("unexpected identity after refresh: %v", err)
	}
	input.SiteIcon = nil
	removed, err := UpsertLinkEmbed(ctx, input)
	if err != nil || removed.SiteIcon != nil || removed.Pictures[0].ID != kept.Pictures[0].ID {
		t.Fatalf("could not retire icon: %v", err)
	}
}
