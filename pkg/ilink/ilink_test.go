package ilink

import (
	"bytes"
	"testing"
)

func TestECBRoundTrip(t *testing.T) {
	key := []byte("0123456789abcdef")
	for _, n := range []int{0, 1, 15, 16, 17, 1000} {
		plain := bytes.Repeat([]byte{'x'}, n)
		enc, err := encryptECB(plain, key)
		if err != nil || len(enc) != paddedSize(n) {
			t.Fatalf("n=%d: %v len=%d", n, err, len(enc))
		}
		dec, err := decryptECB(enc, key)
		if err != nil || !bytes.Equal(dec, plain) {
			t.Fatalf("n=%d round trip", n)
		}
	}
}

func TestStripMarkdown(t *testing.T) {
	in := "## Title\n**bold** and `code`\n# h1"
	if got := StripMarkdown(in); got != "Title\nbold and code\nh1" {
		t.Fatalf("got %q", got)
	}
}

func TestStripMarkdownKeepsURLs(t *testing.T) {
	for in, want := range map[string]string{
		// A token with "__" survives; the markdown link stays a link.
		"余额不足，[点击充值](https://w.im/topup?t=ab__cd.x__y)。": "余额不足，[点击充值](https://w.im/topup?t=ab__cd.x__y)。",
		"**去 https://a.b/c__d 看看**":                      "去 https://a.b/c__d 看看",
		"`https://a.b/x__y` and __bold__":                "https://a.b/x__y and bold",
		"链接：https://a.b/p?q=1__2，然后":                     "链接：https://a.b/p?q=1__2，然后",
	} {
		if got := StripMarkdown(in); got != want {
			t.Errorf("StripMarkdown(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		fn, ct string
		want   int
	}{{"a.png", "", ItemImage}, {"x", "image/jpeg", ItemImage}, {"v.mp4", "", ItemVideo}, {"r.pdf", "application/pdf", ItemFile}} {
		if _, got := classify(c.fn, c.ct); got != c.want {
			t.Fatalf("%s %s: %d", c.fn, c.ct, got)
		}
	}
}
