package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHTML(t *testing.T) {
	cases := map[string]string{
		"# Title":                            "<b>Title</b>",
		"a **b** & <c>":                      "a <b>b</b> &amp; &lt;c&gt;",
		"`**not bold** <x>`":                 "<code>**not bold** &lt;x&gt;</code>",
		"- one\n* two":                       "• one\n• two",
		"see [docs](https://x.io/a?b=1&c=2)": `see <a href="https://x.io/a?b=1&amp;c=2">docs</a>`,
		"[js](javascript:alert(1))":          "[js](javascript:alert(1))",
		"```go\nif a < b {}\n```\nafter":     "\n<pre>if a &lt; b {}</pre>\nafter",
		"~~old~~ new":                        "<s>old</s> new",
		"---":                                "──────────",
	}
	for in, want := range cases {
		if got := HTML(in); got != want {
			t.Errorf("HTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChunks(t *testing.T) {
	if got := Chunks("short"); len(got) != 1 || got[0] != "short" {
		t.Fatalf("short: %q", got)
	}
	code := "```\n" + strings.Repeat("x = 1\n", 1000) + "```\n"
	parts := Chunks("intro\n" + code)
	if len(parts) < 2 {
		t.Fatalf("parts: %d", len(parts))
	}
	for i, p := range parts {
		if n := utf8.RuneCountInString(p); n > MaxChunk {
			t.Errorf("part %d has %d chars", i, n)
		}
		if strings.Count(p, "```")%2 != 0 {
			t.Errorf("part %d has an unbalanced fence", i)
		}
	}
	one := strings.Repeat("长", MaxChunk*2+10)
	parts = Chunks(one)
	total := 0
	for _, p := range parts {
		total += utf8.RuneCountInString(p)
		if utf8.RuneCountInString(p) > MaxChunk {
			t.Errorf("long line chunk too big")
		}
	}
	if total != MaxChunk*2+10 {
		t.Errorf("lost characters: %d", total)
	}
}
