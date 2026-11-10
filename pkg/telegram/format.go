package telegram

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxChunk is how many characters go in one message. Telegram allows 4096
// UTF-16 units after entity parsing; this leaves room for HTML tags and
// characters outside the BMP.
const MaxChunk = 3500

// Chunks splits text into messages of at most MaxChunk characters, at line
// breaks where it can. A fenced code block cut in two is closed and
// reopened so each chunk renders on its own.
func Chunks(text string) []string {
	if utf8.RuneCountInString(text) <= MaxChunk {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	n := 0
	inFence := false
	flush := func() {
		s := cur.String()
		if inFence {
			s += "\n```"
		}
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		cur.Reset()
		n = 0
		if inFence {
			cur.WriteString("```\n")
			n = 4
		}
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		// A single line longer than a chunk is cut by characters.
		for utf8.RuneCountInString(line) > MaxChunk-8 {
			r := []rune(line)
			if n > 0 {
				flush()
			}
			cur.WriteString(string(r[:MaxChunk-8]))
			n += MaxChunk - 8
			flush()
			line = string(r[MaxChunk-8:])
		}
		ln := utf8.RuneCountInString(line)
		if n+ln > MaxChunk-8 && n > 0 {
			flush()
		}
		cur.WriteString(line)
		n += ln
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
		}
	}
	if cur.Len() > 0 {
		s := cur.String()
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	headingRe = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	bulletRe  = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	hrRe      = regexp.MustCompile(`^\s*(-\s*){3,}$|^\s*(\*\s*){3,}$|^\s*(_\s*){3,}$`)
	codeRe    = regexp.MustCompile("`([^`\n]+)`")
	linkRe    = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^\s)]+)\)`)
	boldRe    = regexp.MustCompile(`\*\*([^*\n]+)\*\*|__([^_\n]+)__`)
	strikeRe  = regexp.MustCompile(`~~([^~\n]+)~~`)
)

// HTML renders the common Markdown an agent writes as Telegram HTML:
// headings and **bold** → <b>, `code` and fenced blocks → <code>/<pre>,
// [text](https://…) → links, list markers → bullets. Everything else is
// escaped and left as text.
func HTML(md string) string {
	var b strings.Builder
	lines := strings.Split(md, "\n")
	inFence := false
	var code []string
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				b.WriteString("<pre>" + escape(strings.Join(code, "\n")) + "</pre>")
				code = nil
				inFence = false
			} else {
				inFence = true
			}
			if i < len(lines)-1 {
				b.WriteString("\n")
			}
			continue
		}
		if inFence {
			code = append(code, line)
			continue
		}
		switch {
		case hrRe.MatchString(line):
			line = "──────────"
		case headingRe.MatchString(line):
			line = "<b>" + inline(headingRe.FindStringSubmatch(line)[1]) + "</b>"
		case bulletRe.MatchString(line):
			m := bulletRe.FindStringSubmatch(line)
			line = m[1] + "• " + inline(m[2])
		default:
			line = inline(line)
		}
		b.WriteString(line)
		if i < len(lines)-1 {
			b.WriteString("\n")
		}
	}
	if inFence { // unclosed fence: still show the code
		b.WriteString("<pre>" + escape(strings.Join(code, "\n")) + "</pre>")
	}
	return b.String()
}

// inline renders one line's inline markup. Code spans are cut out first so
// nothing inside them is touched.
func inline(s string) string {
	var spans []string
	s = codeRe.ReplaceAllStringFunc(s, func(m string) string {
		spans = append(spans, "<code>"+escape(m[1:len(m)-1])+"</code>")
		return fmt.Sprintf("\x00%d\x00", len(spans)-1)
	})
	s = escape(s)
	s = linkRe.ReplaceAllStringFunc(s, func(m string) string {
		p := linkRe.FindStringSubmatch(m)
		return `<a href="` + strings.ReplaceAll(p[2], `"`, "&quot;") + `">` + p[1] + "</a>"
	})
	s = boldRe.ReplaceAllStringFunc(s, func(m string) string {
		p := boldRe.FindStringSubmatch(m)
		return "<b>" + p[1] + p[2] + "</b>"
	})
	s = strikeRe.ReplaceAllString(s, "<s>$1</s>")
	for i, span := range spans {
		s = strings.Replace(s, fmt.Sprintf("\x00%d\x00", i), span, 1)
	}
	return s
}

func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
