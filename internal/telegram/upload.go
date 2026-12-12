package telegram

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	bot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"pigram/internal/pi"
	"pigram/internal/uploadstage"
)

// AttachmentKind classifies how a Telegram message's payload is
// handled downstream.
type AttachmentKind int

const (
	// AttachmentNone means no usable attachment was found; the
	// caller should treat the message as text-only.
	AttachmentNone AttachmentKind = iota
	// AttachmentInlineImage means the message carries an image that
	// fits the inline cap and will be sent as pi.ImageContent on the
	// prompt command.
	AttachmentInlineImage
	// AttachmentStaged means the message has a file that did not fit
	// (or was not an image); it was written to uploadstage and the
	// caller must tell Pi where it is.
	AttachmentStaged
)

// Attachment is the outcome of resolving one Telegram message into
// whatever the prompt needs. Exactly one of Images or Path is set.
type Attachment struct {
	Kind AttachmentKind
	// Images is non-empty when Kind == AttachmentInlineImage.
	Images []pi.ImageContent
	// Path is the staged file's absolute path when Kind == AttachmentStaged.
	Path string
	// Mime is the resolved MIME type, useful when the caller logs it.
	Mime string
	// Size is the byte count of the resolved file.
	Size int64
	// Caption is the user's Telegram caption (or empty). The caller
	// may use it directly as the Pi prompt message.
	Caption string
	// Description is a short human summary Pi should know about when
	// the attachment is staged (e.g. "image/png, 12 MB, name=foo.png").
	// Empty for inline images (Pi sees the bytes directly).
	Description string
}

// ResolverOptions configures attachment resolution.
type ResolverOptions struct {
	// Token is the bot token (used for the file download CDN URL).
	Token string
	// Bot is the bot client used by GetFile.
	Bot FileFetcher
	// Stage stores uploaded files. May be nil if the caller only
	// expects small inline images.
	Stage *uploadstage.Store
	// Logger receives resolution diagnostics.
	Logger *slog.Logger
	// InlineImageMaxBytes caps the encoded size of a single image
	// attachment. Images whose base64 would exceed this are staged.
	InlineImageMaxBytes int64
	// MaxFileBytes enforces an absolute upper bound on a single
	// attachment regardless of staging. 0 disables.
	MaxFileBytes int64
}

// FileFetcher is the subset of the bot library's API the resolver
// uses. Tests can substitute a fake without bringing in *bot.Bot.
type FileFetcher interface {
	GetFile(ctx context.Context, params *bot.GetFileParams) (*models.File, error)
}

// Resolver prepares Telegram attachments for the Pi prompt command.
type Resolver struct {
	opts ResolverOptions
}

// NewResolver returns a Resolver; zero-value options get sensible
// fallbacks (5 MiB inline, 20 MiB absolute).
func NewResolver(opts ResolverOptions) *Resolver {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.InlineImageMaxBytes <= 0 {
		opts.InlineImageMaxBytes = 5 << 20
	}
	if opts.MaxFileBytes <= 0 {
		opts.MaxFileBytes = 20 << 20
	}
	return &Resolver{opts: opts}
}

// Resolve inspects a Telegram Message for an attachment we can act
// on and prepares it for the prompt. The returned Attachment is valid
// even when Kind==AttachmentNone (Caption is preserved).
//
// Resolution rules:
//   - photo array → largest PhotoSize, attempt inline; stage if it
//     does not fit
//   - document with image/* MIME → same as photo
//   - document/text or document/binary → stage and tell Pi where the
//     bytes live; Pi can read files via its built-in tools
//   - voice/audio/video/animation → stage
//   - sticker (WebP) → inline as image
//   - everything else → AttachmentNone
func (r *Resolver) Resolve(ctx context.Context, chatID int64, m *models.Message) (Attachment, error) {
	if m == nil {
		return Attachment{}, nil
	}
	caption := strings.TrimSpace(m.Caption)

	// 1. Photo array.
	if len(m.Photo) > 0 {
		fileID, _, w, h := photoFileIDForMessage(m)
		if fileID != "" {
			return r.resolveImage(ctx, chatID, fileID, "image/jpeg", caption,
				fmtDescription("photo", w, h, ""))
		}
	}

	// 2. Image-bearing document.
	if m.Document != nil && m.Document.FileID != "" {
		mime, _ := normalizeImageMIME(m.Document.MimeType, nil)
		if mime != "" {
			desc := fmt.Sprintf("image document (type %s, name %q)", mime, m.Document.FileName)
			return r.resolveImage(ctx, chatID, m.Document.FileID, mime, caption, desc)
		}
		// Non-image document: stage.
		return r.stageFile(ctx, chatID,
			stageSource{fileID: m.Document.FileID, mime: m.Document.MimeType, name: m.Document.FileName, kind: "document"},
			caption)
	}

	// 3. Voice / audio / video / video note / animation.
	src, ok := audioVideoSource(m)
	if ok {
		return r.stageFile(ctx, chatID, src, caption)
	}

	// 4. Sticker. Telegram stickers come in three formats per the Bot
	//    API spec: static .WEBP, animated .TGS (Lottie), and video
	//    .WEBM. Only the WebP form is image-eligible — animated TGS
	//    and video WEBM stickers must be staged for Pi to read via
	//    its own tools rather than inlined as base64 PNG.
	if m.Sticker != nil && m.Sticker.FileID != "" {
		if m.Sticker.IsVideo || m.Sticker.IsAnimated {
			return r.stageFile(ctx, chatID, stageSource{
				fileID: m.Sticker.FileID,
				mime:   stickerContainerType(m.Sticker),
				name:   stickerFileName(m.Sticker),
				kind:   "sticker",
			}, caption)
		}
		return r.resolveImage(ctx, chatID, m.Sticker.FileID, "image/webp", caption,
			fmt.Sprintf("sticker (image/webp, emoji %q)", m.Sticker.Emoji))
	}

	return Attachment{Kind: AttachmentNone, Caption: caption}, nil
}

// stageSource describes a non-image attachment that must be staged.
type stageSource struct {
	fileID, mime, name, kind string
}

// audioVideoSource picks the supported file-audio kind out of the
// message.
func audioVideoSource(m *models.Message) (stageSource, bool) {
	switch {
	case m.Voice != nil && m.Voice.FileID != "":
		return stageSource{fileID: m.Voice.FileID, mime: m.Voice.MimeType, name: "voice.ogg", kind: "voice"}, true
	case m.Audio != nil && m.Audio.FileID != "":
		name := m.Audio.FileName
		if name == "" {
			name = "audio." + extensionFromMIME(m.Audio.MimeType)
		}
		return stageSource{fileID: m.Audio.FileID, mime: m.Audio.MimeType, name: name, kind: "audio"}, true
	case m.Video != nil && m.Video.FileID != "":
		name := m.Video.FileName
		if name == "" {
			name = "video." + extensionFromMIME(m.Video.MimeType)
		}
		return stageSource{fileID: m.Video.FileID, mime: m.Video.MimeType, name: name, kind: "video"}, true
	case m.VideoNote != nil && m.VideoNote.FileID != "":
		return stageSource{fileID: m.VideoNote.FileID, mime: "", name: "video_note.mp4", kind: "video_note"}, true
	case m.Animation != nil && m.Animation.FileID != "":
		name := m.Animation.FileName
		if name == "" {
			name = "animation." + extensionFromMIME(m.Animation.MimeType)
		}
		return stageSource{fileID: m.Animation.FileID, mime: m.Animation.MimeType, name: name, kind: "animation"}, true
	}
	return stageSource{}, false
}

// resolveImage tries inline. If the bytes are too big for the inline
// cap, it stages them instead. If Stage is nil and the bytes do not
// fit, an error is returned.
func (r *Resolver) resolveImage(ctx context.Context, chatID int64, fileID, mime, caption, fallbackDesc string) (Attachment, error) {
	if r.opts.Bot == nil {
		return Attachment{}, errors.New("telegram download: bot is nil")
	}

	// First attempt with the absolute per-file cap so a misconfigured
	// image cannot exhaust bandwidth.
	absCap := r.opts.MaxFileBytes
	inlineCap := r.opts.InlineImageMaxBytes
	if absCap > 0 && absCap < inlineCap {
		inlineCap = absCap
	}
	buf, err := DownloadTelegramFile(ctx, r.opts.Bot, r.opts.Token, fileID, absCap)
	if err != nil {
		// On oversize, try one more time without the absolute cap only
		// if we have a staging path AND the per-file cap was the only
		// reason (MaxFileBytes was 0). This keeps a defensive bound.
		if errors.Is(err, ErrFileTooLarge) && r.opts.Stage != nil && absCap > 0 {
			buf, err = DownloadTelegramFile(ctx, r.opts.Bot, r.opts.Token, fileID, 0)
		}
		if err != nil {
			return Attachment{Kind: AttachmentNone, Caption: caption}, err
		}
	}

	// Trust the bytes; promote/downgrade the advertised mime by sniffing.
	resolved, ok := normalizeImageMIME(mime, buf)
	if !ok {
		// Not actually an image despite the prefix. Stage as raw.
		if r.opts.Stage == nil {
			return Attachment{Kind: AttachmentNone, Caption: caption},
				fmt.Errorf("attachment is not an image (mime=%q, %d bytes)", mime, len(buf))
		}
		path, err := r.opts.Stage.Stage(chatID, fallbackName(mime), buf)
		if err != nil {
			return Attachment{Kind: AttachmentNone, Caption: caption}, err
		}
		return Attachment{
			Kind:        AttachmentStaged,
			Path:        path,
			Mime:        mime,
			Size:        int64(len(buf)),
			Caption:     caption,
			Description: fallbackDesc + fmt.Sprintf(" → %s", path),
		}, nil
	}

	// Inline iff base64 fits the cap.
	encoded := base64.StdEncoding.EncodedLen(len(buf))
	if int64(encoded) <= inlineCap {
		return Attachment{
			Kind:    AttachmentInlineImage,
			Images:  []pi.ImageContent{{Type: "image", Data: base64.StdEncoding.EncodeToString(buf), MimeType: resolved}},
			Mime:    resolved,
			Size:    int64(len(buf)),
			Caption: caption,
		}, nil
	}
	if r.opts.Stage == nil {
		return Attachment{Kind: AttachmentNone, Caption: caption},
			fmt.Errorf("image %d bytes exceeds inline cap %d but uploadstage is not configured",
				len(buf), inlineCap)
	}
	path, err := r.opts.Stage.Stage(chatID, fallbackName(resolved), buf)
	if err != nil {
		return Attachment{Kind: AttachmentNone, Caption: caption}, err
	}
	return Attachment{
		Kind:        AttachmentStaged,
		Path:        path,
		Mime:        resolved,
		Size:        int64(len(buf)),
		Caption:     caption,
		Description: fmt.Sprintf("%s (%s, %.1f MB) staged at %s", fallbackDesc, resolved, float64(len(buf))/(1<<20), path),
	}, nil
}

// stageFile handles any non-image attachment by staging it.
func (r *Resolver) stageFile(ctx context.Context, chatID int64, src stageSource, caption string) (Attachment, error) {
	if r.opts.Stage == nil {
		return Attachment{Kind: AttachmentNone, Caption: caption},
			errors.New(src.kind + " received but uploadstage is not configured")
	}
	if r.opts.Bot == nil {
		return Attachment{}, errors.New("telegram download: bot is nil")
	}
	buf, err := DownloadTelegramFile(ctx, r.opts.Bot, r.opts.Token, src.fileID, r.opts.MaxFileBytes)
	if err != nil {
		return Attachment{Kind: AttachmentNone, Caption: caption}, err
	}
	name := src.name
	if name == "" {
		name = fallbackName(src.mime)
	}
	path, err := r.opts.Stage.Stage(chatID, name, buf)
	if err != nil {
		return Attachment{Kind: AttachmentNone, Caption: caption}, err
	}
	mb := float64(len(buf)) / (1 << 20)
	mime := src.mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	return Attachment{
		Kind:        AttachmentStaged,
		Path:        path,
		Mime:        mime,
		Size:        int64(len(buf)),
		Caption:     caption,
		Description: fmt.Sprintf("%s (%s, %.1f MB) staged at %s", src.kind, mime, mb, path),
	}, nil
}

// fallbackName generates a reasonable filename from a MIME hint.
func fallbackName(mime string) string {
	switch mime {
	case "image/jpeg":
		return "image.jpg"
	case "image/png":
		return "image.png"
	case "image/gif":
		return "image.gif"
	case "image/webp":
		return "image.webp"
	case "video/mp4":
		return "video.mp4"
	case "audio/mpeg":
		return "audio.mp3"
	case "audio/ogg":
		return "audio.ogg"
	}
	if mime == "" {
		return "upload.bin"
	}
	return "upload." + extensionFromMIME(mime)
}

// extensionFromMIME returns the part after "/" in a MIME type.
func extensionFromMIME(mime string) string {
	if i := strings.IndexByte(mime, '/'); i >= 0 {
		return mime[i+1:]
	}
	return "bin"
}

// fmtDescription builds a one-line description for inline log lines.
func fmtDescription(kind string, w, h int, name string) string {
	base := kind
	if w > 0 && h > 0 {
		base = fmt.Sprintf("%s (%dx%d)", kind, w, h)
	}
	if name != "" {
		base += ", name=" + name
	}
	return base
}

// stickerContainerType returns the appropriate MIME/container name for
// a Telegram sticker: image/webp (static), application/x-tgsticker
// (animated Lottie), or video/webm (video sticker).
func stickerContainerType(s *models.Sticker) string {
	if s == nil {
		return ""
	}
	switch {
	case s.IsVideo:
		return "video/webm"
	case s.IsAnimated:
		return "application/x-tgsticker"
	default:
		return "image/webp"
	}
}

// stickerFileName composes a reasonable filename for the staged
// sticker so Pi can address it on disk. Emoji suffixes are not
// included — the file extension alone carries the type, and emojis
// in filenames produce log noise without helping downstream tools.
func stickerFileName(s *models.Sticker) string {
	switch {
	case s == nil || (!s.IsVideo && !s.IsAnimated):
		return "sticker.webp"
	case s.IsVideo:
		return "sticker.webm"
	case s.IsAnimated:
		return "sticker.tgs"
	}
	return "sticker.webp"
}
