package identity

import (
	"encoding/base32"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPasswordHash(t *testing.T) {
	h, err := hashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Errorf("hash = %s", h)
	}
	if !verifyPassword(h, "correct horse") || verifyPassword(h, "correct horsf") {
		t.Error("verification is wrong")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=1,t=1,p=1$a$b", "$argon2id$v=19$m=999999999,t=1,p=1$AAAA$AAAA"} {
		if verifyPassword(bad, "x") {
			t.Errorf("accepted %q", bad)
		}
	}
}

// RFC 6238 appendix B, SHA-1 test secret "12345678901234567890".
func TestTOTPVectors(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 2000000000: "279037"} {
		if got := totpCode(secret, unix/30); got != want {
			t.Errorf("code at %d = %s, want %s", unix, got, want)
		}
	}
}

func TestVerifyTOTPWindowAndReplay(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	step := now.Unix() / 30
	if s, ok := verifyTOTP(secret, totpCode(secret, step-1), now, 0); !ok || s != step-1 {
		t.Error("previous step should be accepted")
	}
	if _, ok := verifyTOTP(secret, totpCode(secret, step-2), now, 0); ok {
		t.Error("two steps back should be refused")
	}
	if _, ok := verifyTOTP(secret, totpCode(secret, step), now, step); ok {
		t.Error("a used step must not be accepted again")
	}
	if _, ok := verifyTOTP(secret, "12345", now, 0); ok {
		t.Error("short code accepted")
	}
}

func TestTOTPURI(t *testing.T) {
	secret := []byte("12345678901234567890")
	u, err := url.Parse(totpURI("demo", "ops@example.com", secret))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" {
		t.Fatalf("uri = %s", u)
	}
	got, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil || string(got) != string(secret) {
		t.Errorf("secret round trip failed: %v", err)
	}
}
