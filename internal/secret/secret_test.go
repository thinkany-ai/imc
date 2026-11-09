package secret

import (
	"strings"
	"testing"
)

func TestBox(t *testing.T) {
	b, _ := NewBox("k1")
	sealed := b.Seal(`{"botToken":"t"}`)
	if !strings.HasPrefix(sealed, "enc:v1:") || strings.Contains(sealed, "botToken") {
		t.Fatalf("sealed: %s", sealed)
	}
	if got, err := b.Open(sealed); err != nil || got != `{"botToken":"t"}` {
		t.Fatalf("open: %q %v", got, err)
	}
	other, _ := NewBox("k2")
	if _, err := other.Open(sealed); err == nil {
		t.Fatal("wrong key must fail")
	}
	plain, _ := NewBox("")
	if _, err := plain.Open(sealed); err == nil {
		t.Fatal("no key must fail on an encrypted value")
	}
	if got, _ := b.Open("plain"); got != "plain" {
		t.Fatal("plaintext passes through")
	}
}

func TestSign(t *testing.T) {
	// Stable vector: hmac-sha256("whsec_x", "1700000000.{}").
	got := Sign("whsec_x", 1700000000, []byte("{}"))
	if !strings.HasPrefix(got, "t=1700000000,v1=") || len(got) != len("t=1700000000,v1=")+64 {
		t.Fatalf("sig: %s", got)
	}
	if Sign("whsec_x", 1700000000, []byte("{}")) != got || Sign("whsec_y", 1700000000, []byte("{}")) == got {
		t.Fatal("signature must depend on the secret only")
	}
}
