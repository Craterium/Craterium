package auth

import (
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyPassword(h, "correct horse battery staple"); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := VerifyPassword(h, "wrong password!"); err != ErrMismatch {
		t.Fatalf("want ErrMismatch, got %v", err)
	}
}

func TestPasswordPolicy(t *testing.T) {
	if CheckPasswordPolicy("short") == nil {
		t.Fatal("short password accepted")
	}
	if err := CheckPasswordPolicy("ten chars!"); err != nil {
		t.Fatalf("10 chars rejected: %v", err)
	}
}

func TestMatchTOTP(t *testing.T) {
	en, err := NewTOTP("Craterium", "alice")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	code, _ := totp.GenerateCode(en.Secret, now)
	step, ok := MatchTOTP(en.Secret, code, now)
	if !ok || step != now.Unix()/30 {
		t.Fatalf("current code: ok=%v step=%d", ok, step)
	}
	prev, _ := totp.GenerateCode(en.Secret, now.Add(-30*time.Second))
	if _, ok := MatchTOTP(en.Secret, prev, now); !ok {
		t.Fatal("previous step should be accepted for clock drift")
	}
	old, _ := totp.GenerateCode(en.Secret, now.Add(-5*time.Minute))
	if _, ok := MatchTOTP(en.Secret, old, now); ok && old != code {
		t.Fatal("old code accepted")
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(3, time.Hour)
	for i := range 3 {
		if !l.Allow("k") {
			t.Fatalf("attempt %d blocked", i)
		}
	}
	if l.Allow("k") {
		t.Fatal("4th attempt allowed")
	}
	if !l.Allow("other") {
		t.Fatal("keys are not independent")
	}
}
