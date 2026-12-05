package auth

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestNewAPIToken(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		tok, prefix, hash := NewAPIToken()
		if !strings.HasPrefix(tok, "crt_") || len(tok) != 4+43 {
			t.Fatalf("token %q", tok)
		}
		if !LooksLikeAPIToken(tok) {
			t.Fatalf("own token rejected: %q", tok)
		}
		if prefix != tok[:10] {
			t.Fatalf("prefix %q of %q", prefix, tok)
		}
		if !bytes.Equal(hash, HashToken(tok)) || len(hash) != 32 {
			t.Fatal("hash is not sha256 of the token")
		}
		if seen[tok] {
			t.Fatal("duplicate token")
		}
		seen[tok] = true
	}
	for _, bad := range []string{"", "crt_", "crts_" + strings.Repeat("a", 43), "crt_" + strings.Repeat("a", 42),
		"crt_" + strings.Repeat("a", 44), "crt_" + strings.Repeat("a", 42) + "-", "CRT_" + strings.Repeat("a", 43)} {
		if LooksLikeAPIToken(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLimiterExhausted(t *testing.T) {
	l := NewLimiter(2, time.Hour)
	if l.Exhausted("a") {
		t.Fatal("fresh key exhausted")
	}
	l.Allow("a")
	if l.Exhausted("a") {
		t.Fatal("exhausted after one of two")
	}
	l.Allow("a")
	if !l.Exhausted("a") {
		t.Fatal("not exhausted after two of two")
	}
	if l.Exhausted("b") {
		t.Fatal("keys share buckets")
	}
}
