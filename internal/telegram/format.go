// Package telegram implements the Telegram webhook integration:
// request validation, update routing, and message delivery.
package telegram

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// maxMessageLen is Telegram's message length limit.
const maxMessageLen = 4096

// splitPlainText splits text into chunks of at most limit runes,
// preferring line breaks and spaces as split points.
func splitPlainText(text string, limit int) []string {
	if limit <= 0 {
		limit = maxMessageLen
	}
	runes := []rune(text)
	if len(runes) <= limit {
		if len(runes) == 0 {
			return []string{""}
		}
		return []string{text}
	}
	var out []string
	start := 0
	for start < len(runes) {
		end := start + limit
		if end >= len(runes) {
			out = append(out, string(runes[start:]))
			break
		}
		window := runes[start:end]
		cut := -1
		for i := len(window) - 1; i > limit/4; i-- {
			if window[i] == '\n' {
				cut = i + 1
				break
			}
		}
		if cut < 0 {
			for i := len(window) - 1; i > limit/4; i-- {
				if window[i] == ' ' {
					cut = i + 1
					break
				}
			}
		}
		if cut < 0 {
			cut = limit
		}
		out = append(out, string(runes[start:start+cut]))
		start += cut
	}
	return out
}

// escapeMarkdownV2Text escapes all characters that must be escaped in
// MarkdownV2 plain text.
func escapeMarkdownV2Text(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if mdNeedsEscape(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// escapeMarkdownV2Code escapes characters that must be escaped inside
// MarkdownV2 code blocks.
func escapeMarkdownV2Code(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, "`", "\\`")
}

// mdNeedsEscape reports whether c must be escaped outside entities in
// MarkdownV2 (the official escape set).
func mdNeedsEscape(c rune) bool {
	switch c {
	case '\\', '_', '*', '[', ']', '(', ')', '~', '`', '>', '#', '+', '-', '=', '|', '{', '}', '.', '!':
		return true
	}
	return false
}

// escapeLinkURL escapes the URL part of a MarkdownV2 inline link:
// only '\' and ')' must be escaped inside the (...) part.
func escapeLinkURL(u string) string {
	var b strings.Builder
	b.Grow(len(u) + 4)
	for _, c := range u {
		if c == '\\' || c == ')' {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Inline rendering: markdown inline syntax -> MarkdownV2 entities.
//
// The renderer is depth-aware: at depth 0 (top level) inline code spans
// become code entities; inside another entity (depth > 0) Telegram does
// not allow code entities, so backticks degrade to literal text. When
// flat is set (heading content, which gets wrapped in bold) emphasis
// is suppressed as well, because bold cannot nest inside bold.
// ---------------------------------------------------------------------------

// inlineR incrementally builds MarkdownV2 output plus the set of rune
// offsets where splitting the output would not cut an entity in half.
type inlineR struct {
	out  []rune
	safe map[int]bool
	flat bool
}

func newInlineR(flat bool) *inlineR {
	return &inlineR{safe: make(map[int]bool), flat: flat}
}

// lit appends source text as escaped MarkdownV2 literals. Every rune
// position is a valid split point.
func (r *inlineR) lit(s string) {
	for _, c := range s {
		r.safe[len(r.out)] = true
		if mdNeedsEscape(c) {
			r.out = append(r.out, '\\')
		}
		r.out = append(r.out, c)
	}
}

// raw appends pre-rendered MarkdownV2 (an entity) with no safe split
// points inside.
func (r *inlineR) raw(s string) {
	r.out = append(r.out, []rune(s)...)
}

// render converts source markdown to MarkdownV2, appending to r.
func (r *inlineR) render(s string, depth int) {
	i := 0
	for i < len(s) {
		j := strings.IndexAny(s[i:], "\\`*_~[!<")
		if j < 0 {
			r.lit(s[i:])
			return
		}
		if j > 0 {
			r.lit(s[i : i+j])
			i += j
		}
		c := s[i]
		consumed := 0
		switch c {
		case '\\':
			consumed = r.sourceEscape(s, i)
		case '`':
			if depth == 0 && !r.flat {
				consumed = r.codeSpan(s, i)
			}
		case '*', '_', '~':
			if !r.flat {
				consumed = r.emphasis(s, i, depth)
			}
		case '[':
			consumed = r.link(s, i, depth)
		case '!':
			if i+1 < len(s) && s[i+1] == '[' {
				if n := r.link(s, i+1, depth); n > 0 {
					consumed = n + 1
				}
			}
		case '<':
			consumed = r.autolink(s, i)
		}
		if consumed > 0 {
			i += consumed
		} else {
			r.lit(s[i : i+1])
			i++
		}
	}
}

// sourceEscape handles a backslash escape in the source markdown and
// returns the bytes consumed (0 means the backslash is literal).
func (r *inlineR) sourceEscape(s string, i int) int {
	if i+1 >= len(s) {
		return 0
	}
	switch nb := s[i+1]; {
	case nb == '\n':
		// Hard line break: emit the newline itself.
		r.lit("\n")
		return 2
	case nb >= 1 && nb <= 126:
		// MarkdownV2 allows escaping any character 1..126, so the
		// source escape is valid output as-is.
		r.safe[len(r.out)] = true
		r.out = append(r.out, '\\', rune(nb))
		return 2
	default:
		// Non-printable-ASCII character after a backslash: drop the
		// backslash and emit the character literally.
		nr, size := utf8.DecodeRuneInString(s[i+1:])
		if nr == utf8.RuneError && size <= 1 {
			return 0
		}
		r.lit(string(nr))
		return 1 + size
	}
}

// codeSpan renders an inline code span starting at s[i] ('`'). It
// returns the bytes consumed, or 0 when there is no closing backtick.
func (r *inlineR) codeSpan(s string, i int) int {
	j := strings.IndexByte(s[i+1:], '`')
	if j < 0 {
		return 0
	}
	content := s[i+1 : i+1+j]
	if strings.TrimSpace(content) == "" {
		return 0
	}
	r.raw("`" + escapeMarkdownV2Code(content) + "`")
	return j + 2
}

// emphasis parses an emphasis construct starting at the delimiter run
// at s[i] and returns the bytes consumed, or 0 when the run is literal.
// Mapping (markdown -> MarkdownV2): ** -> bold (*), * and _ -> italic
// (_), __ -> underline, *** -> bold+italic, ___ -> underline+italic,
// ~~ -> strikethrough.
func (r *inlineR) emphasis(s string, i int, depth int) int {
	c := s[i]
	n := 0
	for i+n < len(s) && s[i+n] == c && n < 3 {
		n++
	}
	if n == 0 || (c == '~' && n != 2) {
		return 0
	}
	var open, close string
	switch {
	case c == '*' && n == 3:
		open, close = "*_", "_*"
	case c == '*' && n == 2:
		open, close = "*", "*"
	case c == '*' && n == 1:
		open, close = "_", "_"
	case c == '_' && n == 3:
		// Underline containing italic; the empty bold entity before
		// the closing underline is the disambiguation Telegram
		// documents for '___'.
		open, close = "___", "_**__"
	case c == '_' && n == 2:
		open, close = "__", "__"
	case c == '_' && n == 1:
		open, close = "_", "_"
	default: // '~' with n == 2
		open, close = "~", "~"
	}
	start := i + n
	if start >= len(s) || isSpaceByte(s[start]) {
		return 0
	}
	// Intraword delimiter runs do not open emphasis (snake_case).
	if i > 0 && isWordByte(s[i-1]) && isWordByte(s[start]) {
		return 0
	}
	// Find the closing run of the same length.
	for j := start + 1; j+n <= len(s); {
		if s[j] != c {
			j++
			continue
		}
		m := 0
		for j+m < len(s) && s[j+m] == c {
			m++
		}
		if m == n {
			if isSpaceByte(s[j-1]) {
				j += m
				continue
			}
			if j+n < len(s) && isWordByte(s[j-1]) && isWordByte(s[j+n]) {
				j += m // intraword close (foo_bar_baz)
				continue
			}
			inner := newInlineR(r.flat)
			inner.render(s[start:j], depth+1)
			r.raw(open + string(inner.out) + close)
			return j + n - i
		}
		j += m
	}
	return 0
}

// link parses [text](url) (or ![alt](url), when s[i] is the '[' after
// a '!') and returns the bytes consumed, or 0 when it is not a
// well-formed link.
func (r *inlineR) link(s string, i int, depth int) int {
	end := strings.IndexByte(s[i+1:], ']')
	if end < 0 {
		return 0
	}
	j := i + 1 + end
	if j+1 >= len(s) || s[j+1] != '(' {
		return 0
	}
	// Find the closing ')', tolerating one level of nested
	// parentheses in the URL (e.g. wikipedia-style links).
	k := -1
	depthP := 0
	for m := j + 2; m < len(s); m++ {
		switch s[m] {
		case '(':
			depthP++
		case ')':
			if depthP == 0 {
				k = m
			} else {
				depthP--
			}
		}
		if k >= 0 {
			break
		}
	}
	if k < 0 {
		return 0
	}
	url := s[j+2 : k]
	text := s[i+1 : j]
	if text == "" || strings.TrimSpace(url) == "" {
		return 0
	}
	if strings.ContainsAny(url, " \t\r\n\x00") {
		return 0 // malformed URL: render as literal text
	}
	inner := newInlineR(r.flat)
	inner.render(text, depth+1)
	r.raw("[" + string(inner.out) + "](" + escapeLinkURL(url) + ")")
	return k + 1 - i
}

// autolink renders <https://...> as an inline link and returns the
// bytes consumed, or 0.
func (r *inlineR) autolink(s string, i int) int {
	k := strings.IndexByte(s[i+1:], '>')
	if k <= 0 {
		return 0
	}
	inner := s[i+1 : i+1+k]
	if !strings.Contains(inner, "://") || strings.ContainsAny(inner, " \t\r\n<") {
		return 0
	}
	r.raw("[" + escapeMarkdownV2Text(inner) + "](" + escapeLinkURL(inner) + ")")
	return k + 2
}

func isSpaceByte(b byte) bool { return b == ' ' || b == '\t' || b == '\n' }

// isWordByte reports whether b is part of a word for the intraword
// emphasis guard. Bytes >= 0x80 (UTF-8 lead/continuation bytes) count
// as word characters.
func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 0x80
}

// rendered is converted plain (non-code) MarkdownV2 text plus the rune
// offsets where a hard split keeps every entity intact.
type rendered struct {
	text string
	safe []int // sorted; a split before text[off] is allowed
}

func renderTo(s string, depth int, flat bool) rendered {
	r := newInlineR(flat)
	r.render(s, depth)
	offs := make([]int, 0, len(r.safe))
	for k := range r.safe {
		offs = append(offs, k)
	}
	sort.Ints(offs)
	return rendered{text: string(r.out), safe: offs}
}

// renderPlain converts a paragraph's inline markdown.
func renderPlain(s string) rendered {
	return renderTo(s, 0, false)
}

// renderHeadingText converts heading content with emphasis suppressed
// (the heading itself is emitted as bold, and bold cannot nest).
func renderHeadingText(s string) rendered {
	return renderTo(s, 1, true)
}

// ---------------------------------------------------------------------------
// Block parsing: markdown source -> converted segments.
// ---------------------------------------------------------------------------

// segment is one converted block of the message.
type segment struct {
	code bool
	lang string
	text string
	safe []int // plain only: sorted rune offsets where a split is allowed
}

// parseBlocks converts markdown source into rendered segments: code
// fences (and GFM tables, which become code blocks), headings,
// blockquotes and paragraphs. Lists are rendered as ordinary
// paragraphs: Telegram has no list entities, so escaped markers
// ("- item", "1. item") display exactly like source markdown.
func parseBlocks(src string) []segment {
	lines := strings.Split(src, "\n")
	var segs []segment
	i := 0
	for i < len(lines) {
		line := strings.TrimSuffix(lines[i], "\r")
		trimmed := strings.TrimLeft(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			i++
			continue
		}
		indent := len(line) - len(trimmed)

		// Fenced code block.
		if indent <= 3 && isFenceOpen(trimmed) {
			marker := trimmed[:3]
			lang := fenceLang(trimmed[3:])
			i++
			var body []string
			for i < len(lines) {
				bline := strings.TrimSuffix(lines[i], "\r")
				bt := strings.TrimLeft(bline, " \t")
				if len(bline)-len(bt) <= 3 && strings.HasPrefix(bt, marker) {
					break
				}
				body = append(body, bline)
				i++
			}
			if i < len(lines) {
				i++ // skip the closing fence line
			}
			segs = append(segs, segment{code: true, lang: lang, text: strings.Join(body, "\n")})
			continue
		}

		// ATX heading.
		if indent <= 3 && strings.HasPrefix(trimmed, "#") {
			h := 0
			for h < len(trimmed) && trimmed[h] == '#' {
				h++
			}
			if h <= 6 && h < len(trimmed) && (trimmed[h] == ' ' || trimmed[h] == '\t') {
				if content := strings.TrimSpace(trimmed[h:]); content != "" {
					segs = append(segs, boldHeading(renderHeadingText(content)))
					i++
					continue
				}
			}
		}

		// Blockquote.
		if indent <= 3 && strings.HasPrefix(trimmed, ">") {
			var qlines []string
			for i < len(lines) {
				qline := strings.TrimSuffix(lines[i], "\r")
				qt := strings.TrimLeft(qline, " \t")
				if qt == "" || !strings.HasPrefix(qt, ">") {
					break
				}
				rest := qt[1:]
				rest = strings.TrimPrefix(rest, " ")
				qlines = append(qlines, rest)
				i++
			}
			if seg := quoteLines(qlines); seg.text != "" {
				segs = append(segs, seg)
			}
			continue
		}

		// GFM table: header row followed by a delimiter row. Rendered
		// as a code block to preserve the column alignment.
		if strings.Contains(trimmed, "|") && i+1 < len(lines) &&
			isTableDelimiter(strings.TrimSpace(strings.TrimSuffix(lines[i+1], "\r"))) {
			var rows []string
			for i < len(lines) {
				t := strings.TrimSpace(strings.TrimSuffix(lines[i], "\r"))
				if t == "" || !strings.Contains(t, "|") {
					break
				}
				rows = append(rows, strings.TrimSuffix(lines[i], "\r"))
				i++
			}
			segs = append(segs, segment{code: true, text: strings.Join(rows, "\n")})
			continue
		}

		// Paragraph (including list items). Ends at a blank line or
		// the start of another block type.
		para := []string{line}
		i++
		for i < len(lines) {
			l := strings.TrimSuffix(lines[i], "\r")
			if strings.TrimSpace(l) == "" {
				break
			}
			t := strings.TrimLeft(l, " \t")
			if isFenceOpen(t) || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ">") {
				break
			}
			if strings.Contains(t, "|") && i+1 < len(lines) &&
				isTableDelimiter(strings.TrimSpace(strings.TrimSuffix(lines[i+1], "\r"))) {
				break
			}
			para = append(para, l)
			i++
		}
		segs = append(segs, paragraph(renderPlain(strings.Join(para, "\n"))))
	}
	return segs
}

func isFenceOpen(t string) bool {
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

// fenceLang extracts the fence's language tag (first word of the info
// string), keeping only sane tag characters.
func fenceLang(info string) string {
	f := strings.Fields(info)
	if len(f) == 0 {
		return ""
	}
	var b strings.Builder
	for _, c := range f[0] {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '+' || c == '#' || c == '-' || c == '.' || c == '_' {
			b.WriteRune(c)
		}
		if b.Len() >= 32 {
			break
		}
	}
	return b.String()
}

// isTableDelimiter reports whether the line is a GFM table delimiter
// row like | --- | :---: |.
func isTableDelimiter(t string) bool {
	if !strings.Contains(t, "|") || !strings.Contains(t, "-") {
		return false
	}
	for _, c := range t {
		switch c {
		case '|', '-', ':', ' ', '\t':
		default:
			return false
		}
	}
	return true
}

// boldHeading renders a heading as a bold line (Telegram has no
// heading entities).
func boldHeading(inner rendered) segment {
	b := make([]rune, 0, len([]rune(inner.text))+6)
	b = append(b, '*')
	b = append(b, []rune(inner.text)...)
	b = append(b, '*', '\n', '\n')
	nl := len(b) - 2
	return segment{text: string(b), safe: []int{0, nl, nl + 1}}
}

// quoteLines renders blockquote lines with Telegram's '>' prefix.
func quoteLines(qlines []string) segment {
	var b []rune
	var safe []int
	for _, q := range qlines {
		if q == "" {
			continue
		}
		if len(b) > 0 {
			safe = append(safe, len(b))
			b = append(b, '\n')
		}
		safe = append(safe, len(b))
		b = append(b, '>')
		b = append(b, []rune(renderPlain(q).text)...)
	}
	if len(b) == 0 {
		return segment{}
	}
	safe = append(safe, len(b))
	b = append(b, '\n')
	safe = append(safe, len(b))
	b = append(b, '\n')
	return segment{text: string(b), safe: safe}
}

// paragraph wraps converted paragraph text with the block separator.
func paragraph(inner rendered) segment {
	b := []rune(inner.text)
	safeSet := make(map[int]bool, len(inner.safe)+2)
	for _, o := range inner.safe {
		safeSet[o] = true
	}
	safeSet[len(b)] = true
	b = append(b, '\n')
	safeSet[len(b)] = true
	b = append(b, '\n')
	safe := make([]int, 0, len(safeSet))
	for k := range safeSet {
		safe = append(safe, k)
	}
	sort.Ints(safe)
	return segment{text: string(b), safe: safe}
}

// ---------------------------------------------------------------------------
// Chunking: pack segments into <= limit rune MarkdownV2 chunks.
// ---------------------------------------------------------------------------

// RenderMarkdownV2 converts the given markdown text to Telegram
// MarkdownV2 and splits it into chunks of at most limit runes. Code
// fences are closed at the end of a chunk and reopened in the next
// one; plain text is split only at positions that do not cut a
// formatting entity in half (when such positions exist).
func RenderMarkdownV2(text string, limit int) []string {
	if limit < 40 {
		limit = maxMessageLen
	}
	segs := parseBlocks(text)
	var chunks []string
	var cur []rune
	inCode := false
	codeLang := ""

	closeCode := func() {
		if !inCode {
			return
		}
		if len(cur) > 0 && cur[len(cur)-1] != '\n' {
			cur = append(cur, '\n')
		}
		cur = append(cur, '`', '`', '`')
		inCode = false
	}
	flush := func() {
		closeCode()
		if len(cur) > 0 {
			chunks = append(chunks, string(cur))
			cur = nil
		}
	}

	for _, seg := range segs {
		if seg.code {
			esc := []rune(escapeMarkdownV2Code(seg.text))
			open := []rune("```" + seg.lang + "\n")
			if inCode {
				// Merge into the open fence when the language matches
				// and it fits (e.g. two consecutive tables).
				if codeLang == seg.lang && len(cur)+1+len(esc)+4 <= limit {
					cur = append(cur, '\n')
					cur = append(cur, esc...)
					continue
				}
				// Otherwise close this fence and open a new one,
				// staying in the same chunk when it fits.
				if len(cur)+6+len(open)+len(esc)+4 <= limit {
					closeCode()
					cur = append(cur, '\n', '\n')
					cur = append(cur, open...)
					cur = append(cur, esc...)
					inCode = true
					codeLang = seg.lang
					continue
				}
				flush()
			} else if len(cur)+len(open)+len(esc)+4 <= limit {
				// Fits in the current chunk: open the fence here.
				cur = append(cur, open...)
				cur = append(cur, esc...)
				inCode = true
				codeLang = seg.lang
				continue
			} else {
				flush()
			}
			if len(open)+len(esc)+4 <= limit {
				cur = append(cur, open...)
				cur = append(cur, esc...)
				inCode = true
				codeLang = seg.lang
				continue
			}
			// Oversized code block: split it by lines across chunks.
			cur = append(cur, open...)
			inCode = true
			rest := esc
			for len(rest) > 0 {
				budget := limit - len(cur) - 4
				if budget < 1 {
					flush()
					cur = append(cur, open...)
					inCode = true
					budget = limit - len(cur) - 4
					if budget < 1 {
						cur = append(cur, rest...)
						break
					}
				}
				n := budget
				if n > len(rest) {
					n = len(rest)
				}
				if n < len(rest) {
					if p := lastNewline(rest[:n]); p >= 0 {
						n = p + 1
					}
				}
				cur = append(cur, rest[:n]...)
				rest = rest[n:]
				if len(rest) > 0 {
					flush()
					cur = append(cur, open...)
					inCode = true
				}
			}
			continue
		}

		// Plain segment.
		if seg.text == "" {
			continue
		}
		if inCode {
			if len(cur)+5 > limit {
				flush()
			} else {
				closeCode()
				cur = append(cur, '\n')
			}
		}
		rs := []rune(seg.text)
		safe := make([]bool, len(rs)+1)
		for _, o := range seg.safe {
			if o >= 0 && o < len(safe) {
				safe[o] = true
			}
		}
		for len(rs) > 0 {
			if len(cur)+len(rs) <= limit {
				cur = append(cur, rs...)
				break
			}
			cut := -1
			if budget := limit - len(cur); budget >= 1 {
				maxCut := budget
				if maxCut > len(rs) {
					maxCut = len(rs)
				}
				for o := maxCut; o >= 1; o-- {
					if safe[o] {
						cut = o
						break
					}
				}
			}
			if cut < 0 {
				if len(cur) > 0 {
					flush()
					continue
				}
				// No safe point even in a fresh chunk: hard cut and
				// rely on the plain-text fallback for that chunk.
				cut = limit
				if cut > len(rs) {
					cut = len(rs)
				}
				if cut < 1 {
					cut = 1
				}
			}
			cur = append(cur, rs[:cut]...)
			flush()
			rs = rs[cut:]
			safe = safe[cut:]
		}
	}
	flush()
	if len(chunks) == 0 {
		chunks = append(chunks, "")
	}
	return chunks
}

func lastNewline(rs []rune) int {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i] == '\n' {
			return i
		}
	}
	return -1
}
