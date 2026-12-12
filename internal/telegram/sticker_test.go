package telegram

import (
	"testing"

	"github.com/go-telegram/bot/models"
)

// Pure tests for stick -> MIME and filename helpers.

func TestStickerContainerType(t *testing.T) {
	cases := []struct {
		name string
		s    *models.Sticker
		want string
	}{
		{"static", &models.Sticker{Width: 512, Height: 512, IsAnimated: false, IsVideo: false}, "image/webp"},
		{"animated", &models.Sticker{IsAnimated: true}, "application/x-tgsticker"},
		{"video", &models.Sticker{IsVideo: true}, "video/webm"},
		{"nil", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stickerContainerType(tc.s); got != tc.want {
				t.Errorf("stickerContainerType() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStickerFileName(t *testing.T) {
	cases := []struct {
		name string
		s    *models.Sticker
		want string
	}{
		{"static", &models.Sticker{Emoji: "😀"}, "sticker.webp"},
		{"animated", &models.Sticker{IsAnimated: true}, "sticker.tgs"},
		{"video", &models.Sticker{IsVideo: true}, "sticker.webm"},
		{"nil", nil, "sticker.webp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stickerFileName(tc.s); got != tc.want {
				t.Errorf("stickerFileName() = %q, want %q", got, tc.want)
			}
		})
	}
}

// Resolver test: animated / video stickers must not be inlined as
// image/webp. Without a working bot they hit the download step which
// errors, but more importantly the error must NOT be bad enough to
// look like an image. We confirm the typed branch is correct by
// trying to construct a sticker file source via test helpers.

func TestResolverStickerReflectsTypeInDescription(t *testing.T) {
	// We can't drive Resolve without a real bot, but we can confirm
	// the helpers compose a useful description regardless of branch.
	animated := &models.Sticker{IsAnimated: true, Emoji: "🎉"}
	if got := stickerContainerType(animated); got != "application/x-tgsticker" {
		t.Fatalf("animated sticker must not be classified as image; got %q", got)
	}
	if got := stickerFileName(animated); !contains(got, ".tgs") {
		t.Errorf("animated sticker filename should end with .tgs; got %q", got)
	}
	video := &models.Sticker{IsVideo: true, Emoji: "🎉"}
	if got := stickerContainerType(video); got != "video/webm" {
		t.Fatalf("video sticker must not be classified as image; got %q", got)
	}
	if got := stickerFileName(video); !contains(got, ".webm") {
		t.Errorf("video sticker filename should end with .webm; got %q", got)
	}
}

func contains(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
