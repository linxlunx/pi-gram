package telegram

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-telegram/bot/models"
)

func TestDetectImageMIMESniffing(t *testing.T) {
	cases := map[string]string{
		"png":  "\x89PNG\r\n\x1a\n" + "ignored",
		"jpeg": "\xff\xd8\xff\xe0\x00\x10JFIF",
		"gif":  "GIF89a..rest",
		"webp": "RIFF....WEBP",
	}
	want := map[string]string{
		"png":  "image/png",
		"jpeg": "image/jpeg",
		"gif":  "image/gif",
		"webp": "image/webp",
	}
	for tag, buf := range cases {
		mime, ok := detectImageMIME([]byte(buf))
		if !ok || mime != want[tag] {
			t.Errorf("%s: got (%q, %v), want %q", tag, mime, ok, want[tag])
		}
	}
	if _, ok := detectImageMIME([]byte("plain text")); ok {
		t.Fatal("plain text should not be detected as image")
	}
	if _, ok := detectImageMIME(nil); ok {
		t.Fatal("nil/short input must not classify as image")
	}
}

func TestNormalizeImageMIMEMapping(t *testing.T) {
	sniff := append([]byte("\x89PNG\r\n\x1a\n"), []byte("more")...)
	if mime, ok := normalizeImageMIME("image/png", sniff); !ok || mime != "image/png" {
		t.Fatalf("image/png: got (%q, %v)", mime, ok)
	}
	if mime, ok := normalizeImageMIME("image/jpg", sniff); !ok || mime != "image/jpeg" {
		t.Fatalf("image/jpg must normalise to image/jpeg, got (%q, %v)", mime, ok)
	}
	if mime, ok := normalizeImageMIME("IMAGE/JPEG", sniff); !ok || mime != "image/jpeg" {
		t.Fatalf("IMAGE/JPEG must normalise to image/jpeg, got (%q, %v)", mime, ok)
	}
	if mime, ok := normalizeImageMIME("text/plain", sniff); !ok || mime != "image/png" {
		t.Fatalf("text/plain + PNG bytes must fall back to sniff, got (%q, %v)", mime, ok)
	}
	if _, ok := normalizeImageMIME("text/plain", []byte("hello")); ok {
		t.Fatal("text/plain + non-image bytes must not classify as image")
	}
}

func TestPhotoFileIDPicksLargest(t *testing.T) {
	m := &models.Message{
		Photo: []models.PhotoSize{
			{FileID: "small", FileSize: 800, Width: 100, Height: 100},
			{FileID: "big", FileSize: 5000, Width: 1920, Height: 1080},
			{FileID: "med", FileSize: 2500, Width: 800, Height: 600},
		},
	}
	id, _, w, h := photoFileIDForMessage(m)
	if id != "big" {
		t.Fatalf("fileID = %q, want big", id)
	}
	if w != 1920 || h != 1080 {
		t.Fatalf("dims = %dx%d, want 1920x1080", w, h)
	}
}

func TestPhotoFileIDPicksByDimsWhenSizesTie(t *testing.T) {
	m := &models.Message{
		Photo: []models.PhotoSize{
			{FileID: "small_dims", FileSize: 1000, Width: 100, Height: 100},
			{FileID: "big_dims", FileSize: 1000, Width: 2000, Height: 2000},
		},
	}
	id, _, _, _ := photoFileIDForMessage(m)
	if id != "big_dims" {
		t.Fatalf("fileID = %q, want big_dims (tiebreak by area)", id)
	}
}

func TestPhotoFileIDEmptyMessage(t *testing.T) {
	if id, _, _, _ := photoFileIDForMessage(nil); id != "" {
		t.Fatalf("nil message should yield empty fileID, got %q", id)
	}
	if id, _, _, _ := photoFileIDForMessage(&models.Message{}); id != "" {
		t.Fatalf("message with no photos should yield empty fileID, got %q", id)
	}
}

func TestDownloadFromURLReadsWithinLimit(t *testing.T) {
	body := bytes.Repeat([]byte("a"), 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	prev := fileHTTPClient
	fileHTTPClient = srv.Client()
	defer func() { fileHTTPClient = prev }()

	got, err := downloadFromURL(context.Background(), srv.URL+"/file/botX/x.bin", 100)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if len(got) != 100 || string(got) != string(body) {
		t.Fatalf("data mismatch: len=%d want %d", len(got), len(body))
	}
}

func TestDownloadFromURLRejectsOversize(t *testing.T) {
	body := bytes.Repeat([]byte("a"), 200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	prev := fileHTTPClient
	fileHTTPClient = srv.Client()
	defer func() { fileHTTPClient = prev }()

	_, err := downloadFromURL(context.Background(), srv.URL+"/file", 100)
	if err == nil {
		t.Fatal("expected ErrTooLarge on oversized download, got nil")
	}
}

func TestDownloadFromURLRejectsNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()

	prev := fileHTTPClient
	fileHTTPClient = srv.Client()
	defer func() { fileHTTPClient = prev }()

	_, err := downloadFromURL(context.Background(), srv.URL+"/file", 1000)
	if err == nil {
		t.Fatal("expected error on 404, got nil")
	}
}

func TestDownloadFromPathEmptyPath(t *testing.T) {
	if _, err := downloadFromPath(context.Background(), "tok", "", 100); err == nil {
		t.Fatal("expected error for empty file path")
	}
}

func TestDownloadTelegramFileRejectsLocalBotAPIPath(t *testing.T) {
	// Reuse the package's existing fakeBot; srv is nil here because
	// we should error before any HTTP work happens.
	fb := &fakeBot{filePath: "/var/lib/telegram-bot-api/files/x.png", fileSize: 100}
	_, err := DownloadTelegramFile(context.Background(), fb, "tok", "fid", 1000)
	if err == nil {
		t.Fatal("expected error when getFile returns an absolute local path")
	}
	if !errors.Is(err, ErrLocalBotAPI) {
		t.Fatalf("err = %v, want ErrLocalBotAPI", err)
	}
}
