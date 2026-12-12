package telegram

import (
	"testing"

	"github.com/go-telegram/bot/models"
)

func TestFallbackNameMappings(t *testing.T) {
	cases := map[string]string{
		"image/jpeg":     "image.jpg",
		"image/png":      "image.png",
		"image/gif":      "image.gif",
		"image/webp":     "image.webp",
		"video/mp4":      "video.mp4",
		"audio/mpeg":     "audio.mp3",
		"audio/ogg":      "audio.ogg",
		"":               "upload.bin",
		"text/plain":     "upload.plain",
		"weird/x":        "upload.x",
		"application/pdf": "upload.pdf",
	}
	for in, want := range cases {
		if got := fallbackName(in); got != want {
			t.Errorf("fallbackName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtensionFromMIME(t *testing.T) {
	cases := map[string]string{
		"image/png":       "png",
		"application/pdf": "pdf",
		"text/plain":      "plain",
		"no-slash":        "bin",
		"":                "bin",
	}
	for in, want := range cases {
		if got := extensionFromMIME(in); got != want {
			t.Errorf("extensionFromMIME(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFmtDescription(t *testing.T) {
	cases := []struct {
		kind, name string
		w, h       int
		want       string
	}{
		{"photo", "", 1920, 1080, "photo (1920x1080)"},
		{"document", "report.pdf", 0, 0, "document, name=report.pdf"},
		{"image", "", 0, 0, "image"},
	}
	for _, tc := range cases {
		got := fmtDescription(tc.kind, tc.w, tc.h, tc.name)
		if got != tc.want {
			t.Errorf("fmtDescription(%q, %d, %d, %q) = %q, want %q",
				tc.kind, tc.w, tc.h, tc.name, got, tc.want)
		}
	}
}

func TestAudioVideoSource(t *testing.T) {
	cases := []struct {
		name     string
		m        *models.Message
		wantKind string
		wantMime string
		ok       bool
	}{
		{"voice", &models.Message{Voice: &models.Voice{FileID: "v", MimeType: "audio/ogg"}}, "voice", "audio/ogg", true},
		{"audio", &models.Message{Audio: &models.Audio{FileID: "a", MimeType: "audio/mpeg", FileName: "song.mp3"}}, "audio", "audio/mpeg", true},
		{"video", &models.Message{Video: &models.Video{FileID: "v2", MimeType: "video/mp4", FileName: "clip.mp4"}}, "video", "video/mp4", true},
		{"note", &models.Message{VideoNote: &models.VideoNote{FileID: "n"}}, "video_note", "", true},
		{"anim", &models.Message{Animation: &models.Animation{FileID: "an", MimeType: "video/mp4", FileName: "x.mp4"}}, "animation", "video/mp4", true},
		{"none", &models.Message{}, "", "", false},
	}
	for _, tc := range cases {
		got, ok := audioVideoSource(tc.m)
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v", tc.name, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.kind != tc.wantKind {
			t.Errorf("%s: kind = %q, want %q", tc.name, got.kind, tc.wantKind)
		}
		if got.mime != tc.wantMime {
			t.Errorf("%s: mime = %q, want %q", tc.name, got.mime, tc.wantMime)
		}
	}
}

func TestResolverNoBotReturnsAttachmentNone(t *testing.T) {
	r := NewResolver(ResolverOptions{})
	att, err := r.Resolve(t.Context(), 1, &models.Message{Photo: []models.PhotoSize{
		{FileID: "x", FileSize: 100, Width: 100, Height: 100},
	}})
	if err == nil {
		t.Fatal("expected error when bot is nil")
	}
	if att.Kind != AttachmentNone {
		t.Fatalf("kind = %v, want AttachmentNone", att.Kind)
	}
}

func TestResolverRejectsImageWithoutStageWhenTooLarge(t *testing.T) {
	// InlineImageMaxBytes forced very small. The bot is nil so the
	// underlying download errors out before the size decision kicks
	// in; we just confirm the resolver doesn't crash and that a
	// missing bot produces a clean error.
	r := NewResolver(ResolverOptions{InlineImageMaxBytes: 1})
	_, err := r.Resolve(t.Context(), 1, &models.Message{
		Document: &models.Document{FileID: "id", FileName: "big.png", MimeType: "image/png"},
	})
	if err == nil {
		t.Fatal("expected error downloading image (bot nil)")
	}
}
