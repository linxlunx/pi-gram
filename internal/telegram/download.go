package telegram

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	bot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// fileAPIBase is the Telegram bot API host for the getFile / file
// download endpoints. The bot uses this directly rather than going
// through the telegram-bot library helper, so we can stream the
// download body into a length-capped reader.
var fileAPIBase = "https://api.telegram.org"

// DownloadTelegramFile fetches the bytes for a Telegram file_id.
//
// It calls getFile to resolve the file_path on Telegram's CDN, then
// performs an HTTPS GET on /file/bot<token>/<file_path> and reads up
// to maxBytes (a fully-buffered copy in memory). If the bytes on the
// wire exceed maxBytes, the connection is closed and ErrTooLarge is
// returned without committing the data to the caller.
//
// This gateway targets the *public* Telegram Bot API. When run
// against a local Bot API server (see Telegram's documentation for
// when and why an operator would do this) getFile returns an
// absolute local path instead of a CDN-relative one. In that case
// the helper returns ErrLocalBotAPI rejection so the operator sees
// a clear message instead of a confusing HTTPS 404. Support for a
// local server would be a follow-up; today's configs all assume
// api.telegram.org.
//
// maxBytes <= 0 means "no upper bound" — useful only for tests.
func DownloadTelegramFile(ctx context.Context, b FileFetcher, token, fileID string, maxBytes int64) ([]byte, error) {
	if fileID == "" {
		return nil, fmt.Errorf("telegram download: empty file id")
	}
	info, err := b.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		return nil, fmt.Errorf("telegram getFile: %w", err)
	}
	if info == nil || info.FilePath == "" {
		return nil, fmt.Errorf("telegram getFile: missing file_path")
	}
	if strings.HasPrefix(info.FilePath, "/") {
		return nil, fmt.Errorf("telegram getFile returned an absolute file_path (%q); "+
			"this gateway only supports the public Bot API CDN. Use a Local Bot API Server "+
			"build wired through a file://io.ReadSeamer if you need local-server support "+
			"(%w)", info.FilePath, ErrLocalBotAPI)
	}
	return downloadFromPath(ctx, token, info.FilePath, maxBytes)
}

// defaultFileHTTPClient is the HTTP client used for Telegram file
// downloads. Tests inject their own client via the package-private
// fileHTTPClient variable below.
var fileHTTPClient = &http.Client{}

// downloadFromPath is the same as DownloadTelegramFile but skips the
// getFile round-trip and uses an explicit file_path. Tests drive it
// directly by overriding fileHTTPClient.
func downloadFromPath(ctx context.Context, token, filePath string, maxBytes int64) ([]byte, error) {
	if filePath == "" {
		return nil, fmt.Errorf("telegram download: empty file path")
	}
	u := fileAPIBase + "/file/bot" + token + "/" + path.Clean("/"+filePath)
	return downloadFromURL(ctx, u, maxBytes)
}

// downloadFromURL is the testable form of downloadFromPath: it does
// the GET against an explicit URL. The token is no longer relevant
// here — the URL must already include whatever auth the caller chose.
func downloadFromURL(ctx context.Context, urlStr string, maxBytes int64) ([]byte, error) {
	parsed, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("telegram download: bad url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("telegram download: new request: %w", err)
	}
	resp, err := fileHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram download: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telegram download: status %d", resp.StatusCode)
	}
	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(resp.Body, maxBytes+1)
	}
	buf, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("telegram download: read: %w", err)
	}
	if maxBytes > 0 && int64(len(buf)) > maxBytes {
		return nil, fmt.Errorf("telegram download: file too large (%d > %d bytes) (%w)",
			len(buf), maxBytes, ErrFileTooLarge)
	}
	return buf, nil
}

// ErrFileTooLarge signals that a download was bigger than the cap.
type errFileTooLarge struct{}

func (errFileTooLarge) Error() string { return "telegram file too large for configured cap" }

// ErrFileTooLarge is the sentinel returned by DownloadTelegramFile.
var ErrFileTooLarge = errFileTooLarge{}

// ErrLocalBotAPI is returned when getFile hands back an absolute
// local path, indicating a self-hosted Bot API server. The current
// gateway only supports the public CDN.
var ErrLocalBotAPI = errors.New("telegram Local Bot API server detected; pigram currently only supports the public Bot API CDN")

// photoFileIDForMessage selects the largest PhotoSize in a Message and
// returns its FileID. Picks by FileSize first, then Width*Height as a
// tiebreak (Telegram reports both, in doubt the one Telegram thinks is
// the bigger send wins).
func photoFileIDForMessage(m *models.Message) (fileID string, size int, width int, height int) {
	if m == nil || len(m.Photo) == 0 {
		return "", 0, 0, 0
	}
	best := m.Photo[0]
	for _, p := range m.Photo[1:] {
		if p.FileSize > best.FileSize {
			best = p
			continue
		}
		if p.FileSize == best.FileSize && p.Width*p.Height > best.Width*best.Height {
			best = p
		}
	}
	return best.FileID, best.FileSize, best.Width, best.Height
}

// detectImageMIME peeks at the first 512 bytes of an image payload to
// identify its format. Only the formats Pi accepts are reported back
// with a non-empty mime; other bytes are returned as ("", false) so
// the caller can stage-and-tell instead of inline.
func detectImageMIME(buf []byte) (mime string, ok bool) {
	if len(buf) < 8 {
		return "", false
	}
	// PNG: 89 50 4E 47 0D 0A 1A 0A
	if buf[0] == 0x89 && buf[1] == 'P' && buf[2] == 'N' && buf[3] == 'G' {
		return "image/png", true
	}
	// JPEG: FF D8 FF
	if buf[0] == 0xFF && buf[1] == 0xD8 && buf[2] == 0xFF {
		return "image/jpeg", true
	}
	// GIF: "GIF87a" or "GIF89a"
	if string(buf[:6]) == "GIF87a" || string(buf[:6]) == "GIF89a" {
		return "image/gif", true
	}
	// WebP: "RIFF"...."WEBP"
	if string(buf[:4]) == "RIFF" && len(buf) >= 12 && string(buf[8:12]) == "WEBP" {
		return "image/webp", true
	}
	return "", false
}

// normalizeImageMIME accepts a Telegram-reported MimeType and falls
// back to byte sniffing when the field is absent. The returned value
// is one of png/jpeg/gif/webp or "" when unsupported.
func normalizeImageMIME(reported string, sniff []byte) (string, bool) {
	if reported != "" {
		r := strings.ToLower(strings.TrimSpace(reported))
		switch r {
		case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp":
			if r == "image/jpg" {
				r = "image/jpeg"
			}
			return r, true
		}
	}
	return detectImageMIME(sniff)
}
