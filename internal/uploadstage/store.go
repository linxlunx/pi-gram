// Package uploadstage manages files the gateway stages on behalf of
// Telegram messages that are too large (or of a type) to inline into
// the Pi prompt. Files live under <Dir>/<chatID>/<name>, where the
// directory layout and permissions match the rest of the service.
//
// Staged files are deleted by an aging + size-cap policy enforced by
// Prune. The runner is idempotent and tolerant of races with in-flight
// pi tasks (files vanishing mid-prune are simply skipped).
package uploadstage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Store stages uploaded files in a per-chat directory under Dir.
// A zero value with explicit NewStore is the canonical constructor.
type Store struct {
	// Dir is the root directory. It is created on first write if it
	// does not exist. Per-chat subdirectories are created on demand.
	Dir string
	// MaxBytes is the per-file size cap. Writes that exceed it return
	// an error before any bytes hit disk.
	MaxBytes int64
	// TTL deletes files older than this on every Prune call. A zero
	// value disables age-based pruning (size cap still applies).
	TTL time.Duration
	// MaxTotalBytes enforces an aggregate cap across all chat
	// directories. A zero value disables it.
	MaxTotalBytes int64
}

// NewStore returns a Store with defaults for any zero-valued field.
// MaxBytes <= 0 → 20 MiB (Telegram bot API download ceiling).
// TTL <= 0 → 24 hours.
// MaxTotalBytes <= 0 → 1 GiB.
func NewStore(dir string) *Store {
	s := &Store{Dir: dir}
	if s.MaxBytes <= 0 {
		s.MaxBytes = 20 << 20
	}
	if s.TTL <= 0 {
		s.TTL = 24 * time.Hour
	}
	if s.MaxTotalBytes <= 0 {
		s.MaxTotalBytes = 1 << 30
	}
	return s
}

// ChatDir is the absolute path of the per-chat staging directory.
// It does not touch the filesystem.
func (s *Store) ChatDir(chatID int64) string {
	return filepath.Join(s.Dir, fmt.Sprintf("%d", chatID))
}

// Stage writes data to <Dir>/<chatID>/<basename>. The basename is
// prefixed with a unix-nano timestamp and a short random token so two
// uploads with the same filename never collide. The chat directory is
// created on demand with mode 0o700; the file is written with mode
// 0o600.
//
// The returned path is the file path as written. If data exceeds
// MaxBytes, no file is created and ErrTooLarge is returned.
func (s *Store) Stage(chatID int64, name string, data []byte) (string, error) {
	if s.Dir == "" {
		return "", errors.New("uploadstage: empty directory")
	}
	if int64(len(data)) > s.MaxBytes {
		return "", fmt.Errorf("uploadstage: file too large: %d > %d bytes (%w)",
			len(data), s.MaxBytes, ErrTooLarge)
	}
	dir := s.ChatDir(chatID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("uploadstage: create chat dir: %w", err)
	}
	ts := time.Now().UnixNano()
	tok := randomToken()
	safeName := safeFilename(name)
	if safeName == "" {
		safeName = "upload.bin"
	}
	path := filepath.Join(dir, fmt.Sprintf("%d-%s-%s", ts, tok, safeName))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("uploadstage: write file: %w", err)
	}
	return path, nil
}

// HasSpace reports whether writing `next` additional bytes would keep
// the staged set at or below MaxTotalBytes. Files outside the store
// (e.g. ones that vanished mid-prune) are not counted. The check is
// best-effort under concurrent writes; the caller should treat a true
// return as a precondition, not a guarantee.
func (s *Store) HasSpace(next int64) (bool, int64) {
	if s.MaxTotalBytes <= 0 {
		return true, 0
	}
	var total int64
	_ = filepath.WalkDir(s.Dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		return nil
	})
	return total+next <= s.MaxTotalBytes, total
}

// Prune deletes staged files older than TTL, then trims the dir to
// fit under MaxTotalBytes. Per-chat subdirectories are never deleted
// if empty (cheap, lets the operator inspect them by hand). Errors
// are collected per file rather than aborting the run.
//
// Returns the list of deleted paths and any non-fatal errors (e.g.
// permission issues, races with in-flight writes).
func (s *Store) Prune(logger *slog.Logger) (deleted []string, errs []error) {
	if logger == nil {
		logger = slog.Default()
	}
	if s.Dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []error{err}
	}

	type candidate struct {
		path  string
		mtime time.Time
		size  int64
	}
	var cands []candidate

	for _, chat := range entries {
		chatPath := filepath.Join(s.Dir, chat.Name())
		if !chat.IsDir() {
			continue
		}
		files, err := os.ReadDir(chatPath)
		if err != nil {
			errs = append(errs, fmt.Errorf("read chat dir %s: %w", chatPath, err))
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			full := filepath.Join(chatPath, f.Name())
			info, err := os.Stat(full)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				errs = append(errs, err)
				continue
			}
			// Age-based prune first.
			if s.TTL > 0 {
				if time.Since(info.ModTime()) > s.TTL {
					if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
						errs = append(errs, err)
						continue
					}
					deleted = append(deleted, full)
					logger.Info("pruned upload (age)",
						"path", full,
						"age", time.Since(info.ModTime()).String())
					continue
				}
			}
			cands = append(cands, candidate{path: full, mtime: info.ModTime(), size: info.Size()})
		}
	}

	// Size-cap prune: oldest first.
	if s.MaxTotalBytes > 0 {
		sort.Slice(cands, func(i, j int) bool {
			return cands[i].mtime.Before(cands[j].mtime)
		})
		var total int64
		for _, c := range cands {
			total += c.size
		}
		for _, c := range cands {
			if total <= s.MaxTotalBytes {
				break
			}
			if err := os.Remove(c.path); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					total -= c.size
					continue
				}
				errs = append(errs, err)
				continue
			}
			deleted = append(deleted, c.path)
			total -= c.size
			logger.Info("pruned upload (size cap)",
				"path", c.path,
				"new_total", humanBytes(total))
		}
	}
	return deleted, errs
}

// ErrTooLarge is returned by Stage when a write would exceed the
// per-file cap.
var ErrTooLarge = errors.New("upload exceeds per-file size limit")

// randomToken returns a short hex string ensuring distinct names.
func randomToken() string {
	var b [6]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		// rand on the OS's crypto source essentially never fails.
		// Fall back to nanoseconds encoded in hex if it does.
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// safeFilename strips path separators and collapses characters that
// are awkward on the bash command line Pi might use to address the
// file. Empty input falls back to the caller-supplied default.
func safeFilename(name string) string {
	name = filepath.Base(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	name = strings.ReplaceAll(name, " ", "_")
	name = strings.ReplaceAll(name, "\n", "")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\t", "")
	// Drop leading dots so a curious filename never creates a hidden file.
	for strings.HasPrefix(name, ".") {
		name = name[1:]
	}
	return name
}

func humanBytes(n int64) string {
	const k = 1024
	if n < k {
		return fmt.Sprintf("%d", n)
	}
	div, exp := int64(k), 0
	for n2 := n / k; n2 >= k; n2 /= k {
		div *= k
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGT"[exp])
}
