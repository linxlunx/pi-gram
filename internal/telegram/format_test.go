package telegram

import (
	"strings"
	"testing"
)

func TestEscapeMarkdownV2Text(t *testing.T) {
	got := escapeMarkdownV2Text("a_b*c[d](e)~f`g>h#i+j-k=l|m{n}o.p!q\\r")
	want := `a\_b\*c\[d\]\(e\)\~f\` + "`" + `g\>h\#i\+j\-k\=l\|m\{n\}o\.p\!q\\r`
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestEscapeMarkdownV2Code(t *testing.T) {
	got := escapeMarkdownV2Code("a`b\\c")
	want := "a\\`b\\\\c"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSplitPlainText(t *testing.T) {
	text := strings.Repeat("word ", 3000) // 15000 runes
	chunks := splitPlainText(text, 1000)
	if len(chunks) < 10 {
		t.Fatalf("expected >=10 chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if len([]rune(c)) > 1000 {
			t.Fatalf("chunk too long: %d", len([]rune(c)))
		}
	}
	var rebuilt strings.Builder
	for _, c := range chunks {
		rebuilt.WriteString(c)
	}
	if rebuilt.String() != text {
		t.Fatal("split lost content")
	}
}

func TestSplitPlainTextShort(t *testing.T) {
	if got := splitPlainText("hi", 4096); len(got) != 1 || got[0] != "hi" {
		t.Fatalf("got %v", got)
	}
	if got := splitPlainText("", 4096); len(got) != 1 {
		t.Fatalf("empty text should yield one chunk, got %v", got)
	}
}

func TestSplitPlainTextPrefersNewline(t *testing.T) {
	text := strings.Repeat("a", 999) + "\n" + strings.Repeat("b", 100)
	chunks := splitPlainText(text, 1000)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	if strings.HasSuffix(chunks[0], "a") {
		t.Fatal("expected split at the newline")
	}
}

func TestRenderMarkdownV2PreservesFormatting(t *testing.T) {
	got := RenderMarkdownV2("**bold**, *italic*, `code`, ~~gone~~, __under__", maxMessageLen)
	want := "*bold*, _italic_, `code`, ~gone~, __under__\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2BoldItalic(t *testing.T) {
	got := RenderMarkdownV2("***both*** and **_mix_**", maxMessageLen)
	want := "*_both_* and *_mix_*\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2EscapesEverythingElse(t *testing.T) {
	got := RenderMarkdownV2("The kernel is 6.1.0. (really!)", maxMessageLen)
	want := "The kernel is 6\\.1\\.0\\. \\(really\\!\\)\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2SnakeCaseNotItalic(t *testing.T) {
	got := RenderMarkdownV2("use snake_case_name here", maxMessageLen)
	want := "use snake\\_case\\_name here\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2UnmatchedDelimiters(t *testing.T) {
	// Content of an emphasis construct must not start with whitespace,
	// so a stray '*' renders literally.
	got := RenderMarkdownV2("a * b * c **d", maxMessageLen)
	want := "a \\* b \\* c \\*\\*d\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2SourceEscape(t *testing.T) {
	got := RenderMarkdownV2("\\*not emphasis\\*", maxMessageLen)
	want := "\\*not emphasis\\*\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2Heading(t *testing.T) {
	got := RenderMarkdownV2("## Status report", maxMessageLen)
	want := "*Status report*\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// Bold inside a heading is demoted: bold cannot nest inside bold.
	got2 := RenderMarkdownV2("## Head with **bold**", maxMessageLen)
	want2 := "*Head with \\*\\*bold\\*\\**\n\n"
	if len(got2) != 1 || got2[0] != want2 {
		t.Fatalf("got  %q\nwant %q", got2, want2)
	}
}

func TestRenderMarkdownV2Blockquote(t *testing.T) {
	got := RenderMarkdownV2("> quoted **bold**\n> second line", maxMessageLen)
	want := ">quoted *bold*\n>second line\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2Link(t *testing.T) {
	got := RenderMarkdownV2("See [Pi docs](https://pi.dev/docs) now", maxMessageLen)
	want := "See [Pi docs](https://pi.dev/docs) now\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// URL parentheses are balanced-aware and only ')' and '\' are
	// escaped inside the URL part.
	got2 := RenderMarkdownV2("[x](https://en.wikipedia.org/wiki/Foo_(bar))", maxMessageLen)
	want2 := "[x](https://en.wikipedia.org/wiki/Foo_(bar\\))\n\n"
	if len(got2) != 1 || got2[0] != want2 {
		t.Fatalf("got  %q\nwant %q", got2, want2)
	}
}

func TestRenderMarkdownV2Image(t *testing.T) {
	// Telegram sendMessage cannot embed images; the alt text becomes a
	// link instead.
	got := RenderMarkdownV2("![alt text](https://example.com/i.png)", maxMessageLen)
	want := "[alt text](https://example.com/i.png)\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2Autolink(t *testing.T) {
	got := RenderMarkdownV2("go to <https://example.com/a?b=1> now", maxMessageLen)
	want := "go to [https://example\\.com/a?b\\=1](https://example.com/a?b=1) now\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2Lists(t *testing.T) {
	got := RenderMarkdownV2("- step one\n- step `two`\n1. numbered", maxMessageLen)
	want := "\\- step one\n\\- step `two`\n1\\. numbered\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2CodeFence(t *testing.T) {
	text := "Before\n```go\nfmt.Println(\"hi\")\n```\nAfter."
	got := RenderMarkdownV2(text, maxMessageLen)
	want := "Before\n\n```go\nfmt.Println(\"hi\")\n```\nAfter\\.\n\n"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2Table(t *testing.T) {
	text := "| a | b |\n|---|---|\n| 1 | 2 |"
	got := RenderMarkdownV2(text, maxMessageLen)
	want := "```\n| a | b |\n|---|---|\n| 1 | 2 |\n```"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestRenderMarkdownV2AdjacentCodeBlocks(t *testing.T) {
	text := "| a | b |\n|---|---|\n| 1 | 2 |\n\n```go\nx := 1\n```\n\nAfter."
	chunks := RenderMarkdownV2(text, maxMessageLen)
	if len(chunks) != 1 {
		t.Fatalf("got %d chunks: %q", len(chunks), chunks)
	}
	got := chunks[0]
	// Two separate fences, both properly closed, and the following
	// paragraph not glued onto the code content.
	if strings.Count(got, "```") != 4 {
		t.Fatalf("expected 4 fence markers, got %q", got)
	}
	if !strings.Contains(got, "x := 1\n```\nAfter") {
		t.Fatalf("closing fence or separator wrong: %q", got)
	}
}

func TestRenderMarkdownV2MultipleChunksFences(t *testing.T) {
	var lines []string
	for i := 0; i < 200; i++ {
		lines = append(lines, "x")
	}
	text := "```\n" + strings.Join(lines, "\n") + "\n```"
	chunks := RenderMarkdownV2(text, 100)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len([]rune(c)) > 100 {
			t.Fatalf("chunk %d exceeds limit: %d runes", i, len([]rune(c)))
		}
		if strings.Count(c, "```") != 2 {
			t.Fatalf("chunk %d does not have balanced fences: %q", i, c)
		}
	}
}

func TestRenderMarkdownV2UnterminatedFence(t *testing.T) {
	text := "text\n```go\nunclosed code"
	chunks := RenderMarkdownV2(text, maxMessageLen)
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d", len(chunks))
	}
	if strings.Count(chunks[0], "```") != 2 {
		t.Fatalf("unterminated fence not closed: %q", chunks[0])
	}
}

func TestRenderMarkdownV2SplitsLongText(t *testing.T) {
	text := strings.Repeat("word ", 3000) // 15000 runes
	chunks := RenderMarkdownV2(text, 1000)
	if len(chunks) < 10 {
		t.Fatalf("expected >=10 chunks, got %d", len(chunks))
	}
	total := 0
	for _, c := range chunks {
		if len([]rune(c)) > 1000 {
			t.Fatalf("chunk too long: %d", len([]rune(c)))
		}
		total += len([]rune(c))
	}
	if total != len([]rune(text))+2 { // paragraph separator "\n\n" is added
		t.Fatalf("content lost or duplicated: %d runes vs %d", total, len([]rune(text))+2)
	}
}

func TestRenderMarkdownV2DoesNotSplitEntities(t *testing.T) {
	text := strings.Repeat("a ", 300) + "**bold middle**" + strings.Repeat(" b", 300)
	chunks := RenderMarkdownV2(text, 100)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len([]rune(c)) > 100 {
			t.Fatalf("chunk %d exceeds limit: %d runes", i, len([]rune(c)))
		}
		if strings.Count(c, "*")%2 != 0 {
			t.Fatalf("chunk %d splits a bold entity: %q", i, c)
		}
	}
}

func TestRenderMarkdownV2Empty(t *testing.T) {
	got := RenderMarkdownV2("", maxMessageLen)
	if len(got) != 1 || got[0] != "" {
		t.Fatalf("got %q", got)
	}
}

func TestRenderMarkdownV2PreservesOrder(t *testing.T) {
	text := "one\n\n---\n\ntwo"
	chunks := RenderMarkdownV2(text, maxMessageLen)
	joined := strings.Join(chunks, "")
	if !strings.Contains(joined, "one") || !strings.Contains(joined, "two") {
		t.Fatalf("content lost: %q", joined)
	}
}
