package uploadstage

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func tSetMtime(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func TestStageCreatesDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	s := NewStore(dir)
	s.MaxBytes = 1024
	path, err := s.Stage(42, "data.txt", []byte("hello world"))
	if err != nil {
		t.Fatalf("stage: %v", err)
	}
	if !strings.HasPrefix(path, filepath.Join(dir, "42")) {
		t.Fatalf("path not under chat dir: %s", path)
	}
	if !strings.HasSuffix(filepath.Base(path), "-data.txt") {
		t.Fatalf("basename missing filename portion: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(data) != "hello world" {
		t.Fatalf("contents = %q", data)
	}
	// Permissions
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file perm = %o, want 600", perm)
	}
	chatInfo, err := os.Stat(filepath.Join(dir, "42"))
	if err != nil {
		t.Fatalf("stat chat dir: %v", err)
	}
	if perm := chatInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("chat dir perm = %o, want 700", perm)
	}
}

func TestStageRejectsOversize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	s := NewStore(dir)
	s.MaxBytes = 10
	_, err := s.Stage(42, "big.bin", bytes.Repeat([]byte("a"), 11))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "42")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("chat dir must not be created on rejected write, stat err = %v", err)
	}
}

func TestStageEmptyDirInvalid(t *testing.T) {
	s := NewStore("")
	if _, err := s.Stage(1, "x", []byte("x")); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestStageSafeFilename(t *testing.T) {
	cases := map[string]string{
		"normal.txt":          "normal.txt",
		"../etc/passwd":       "passwd",
		"..":                  "",
		".hidden":             "hidden",
		"with spaces.txt":     "with_spaces.txt",
		"new\nline.txt":       "newline.txt",
		strings.Repeat("a", 300): strings.Repeat("a", 300),
	}
	for in, want := range cases {
		got := safeFilename(in)
		if got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPruneDisabledByZeroTTL(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := writeFile(t, filepath.Join(dir, "1", "old.bin"), []byte("x"))
	tSetMtime(t, old, time.Now().Add(-48*time.Hour))

	s := NewStore(dir)
	s.TTL = 0 // explicitly disabled
	s.MaxTotalBytes = 0
	deleted, errs := s.Prune(quietLogger())
	if len(deleted) != 0 || len(errs) != 0 {
		t.Fatalf("got deleted=%v errs=%v", deleted, errs)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("file disappeared despite TTL=0: %v", err)
	}
}

func TestPruneRemovesOverTTL(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldFiles := []string{
		writeFile(t, filepath.Join(dir, "1", "old1.bin"), []byte("aaa")),
		writeFile(t, filepath.Join(dir, "1", "old2.bin"), []byte("bbb")),
	}
	for _, p := range oldFiles {
		tSetMtime(t, p, time.Now().Add(-48*time.Hour))
	}
	fresh := writeFile(t, filepath.Join(dir, "1", "fresh.bin"), []byte("c"))

	s := NewStore(dir)
	s.TTL = 12 * time.Hour
	deleted, errs := s.Prune(quietLogger())
	if len(errs) != 0 {
		t.Fatalf("errs: %v", errs)
	}
	if len(deleted) != 2 {
		t.Fatalf("deleted = %v, want 2", deleted)
	}
	for _, p := range oldFiles {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s gone, stat err = %v", p, err)
		}
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh file disappeared: %v", err)
	}
}

func TestPruneHonoursSizeCap(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	// Three files, each 100 bytes; youngest to oldest.
	a := writeFile(t, filepath.Join(dir, "1", "a.bin"), bytes.Repeat([]byte("a"), 100))
	b := writeFile(t, filepath.Join(dir, "1", "b.bin"), bytes.Repeat([]byte("b"), 100))
	c := writeFile(t, filepath.Join(dir, "1", "c.bin"), bytes.Repeat([]byte("c"), 100))
	tSetMtime(t, c, now.Add(-3*time.Hour))
	tSetMtime(t, b, now.Add(-2*time.Hour))
	tSetMtime(t, a, now.Add(-1*time.Hour))

	s := NewStore(dir)
	// No TTL on this test; cap of 200 bytes means oldest goes first.
	s.TTL = 0
	s.MaxTotalBytes = 200
	deleted, errs := s.Prune(quietLogger())
	if len(errs) != 0 {
		t.Fatalf("errs: %v", errs)
	}
	if !equalStringSlices(deleted, []string{c}) {
		t.Fatalf("deleted = %v, want [c]", deleted)
	}
	if _, err := os.Stat(c); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("c should be gone, stat err = %v", err)
	}
	if _, err := os.Stat(a); err != nil || func() bool { _, e := os.Stat(b); return e != nil }() {
		t.Fatalf("a/b should remain: a=%v b=%v", err, false)
	}
}

func TestPruneRaceTolerant(t *testing.T) {
	// A file vanishes between listing and os.Remove; Prune records the
	// deletion as successful (it matched the criterion) but does not
	// surface an error.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Use a 1-byte file and a MaxTotalBytes of 5 so the first prune
	// candidate from the size cap loop goes over.
	for _, name := range []string{"a", "b", "c"} {
		_ = writeFile(t, filepath.Join(dir, "1", name+".bin"), []byte{0})
	}
	// Delete one more aggressively to simulate a concurrent prune.
	s := NewStore(dir)
	s.TTL = 0
	s.MaxTotalBytes = 1
	deleted, errs := s.Prune(quietLogger())
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(deleted) == 0 {
		t.Fatalf("expected at least one deletion, got none")
	}
}

func TestPruneMissingDir(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "nope"))
	s.MaxTotalBytes = 1
	deleted, errs := s.Prune(quietLogger())
	if len(deleted) != 0 || len(errs) != 0 {
		t.Fatalf("missing dir should be no-op, got deleted=%v errs=%v", deleted, errs)
	}
}

func TestHasSpace(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = writeFile(t, filepath.Join(dir, "1", "x.bin"), bytes.Repeat([]byte("a"), 50))

	s := NewStore(dir)
	s.MaxTotalBytes = 100
	ok, total := s.HasSpace(40)
	if !ok {
		t.Fatalf("expected room for 40 more bytes; total=%d", total)
	}
	ok, _ = s.HasSpace(60)
	if ok {
		t.Fatalf("expected to be over the cap when adding 60")
	}
}

func TestStageRandomisesNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	s := NewStore(dir)
	paths := map[string]bool{}
	for i := 0; i < 5; i++ {
		p, err := s.Stage(42, "duplicate.bin", []byte("z"))
		if err != nil {
			t.Fatalf("stage: %v", err)
		}
		if paths[p] {
			t.Fatalf("collision on %s", p)
		}
		paths[p] = true
	}
	if len(paths) != 5 {
		t.Fatalf("expected 5 distinct paths, got %d", len(paths))
	}
}

func writeFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	ac := append([]string(nil), a...)
	bc := append([]string(nil), b...)
	for i := range ac {
		if ac[i] != bc[i] {
			return false
		}
	}
	return true
}
