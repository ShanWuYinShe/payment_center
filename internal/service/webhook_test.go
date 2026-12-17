package service

import (
	"strings"
	"testing"
)

const testWebhookKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestWebhookCipherRoundTripAndTamper(t *testing.T) {
	cipher, err := NewWebhookCipher(testWebhookKeyHex)
	if err != nil {
		t.Fatalf("NewWebhookCipher: %v", err)
	}
	secret := "whsec_" + strings.Repeat("ab", 32)
	enc1, err := cipher.Encrypt(secret)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	enc2, err := cipher.Encrypt(secret)
	if err != nil {
		t.Fatalf("Encrypt second: %v", err)
	}
	if enc1 == enc2 {
		t.Fatalf("encryption must use a fresh random nonce each time")
	}
	if enc1 == secret || strings.Contains(enc1, secret) || strings.Contains(enc1, strings.TrimPrefix(secret, "whsec_")) {
		t.Fatalf("ciphertext must not contain plaintext secret")
	}
	for i, enc := range []string{enc1, enc2} {
		plain, err := cipher.Decrypt(enc)
		if err != nil || plain != secret {
			t.Fatalf("Decrypt(%d): plain=%q err=%v", i, plain, err)
		}
	}
	// 篡改密文尾部必须认证失败。
	raw := []byte(enc1)
	if raw[len(raw)-1] == 'A' {
		raw[len(raw)-1] = 'B'
	} else {
		raw[len(raw)-1] = 'A'
	}
	if _, err := cipher.Decrypt(string(raw)); err == nil {
		t.Fatalf("tampered ciphertext must not decrypt")
	}
	if _, err := cipher.Decrypt("not-base64!"); err == nil {
		t.Fatalf("invalid base64 must be rejected")
	}
	if _, err := cipher.Decrypt("AAAA"); err == nil {
		t.Fatalf("short ciphertext must be rejected")
	}
	other, err := NewWebhookCipher(strings.Repeat("f", 64))
	if err != nil {
		t.Fatalf("NewWebhookCipher other: %v", err)
	}
	if _, err := other.Decrypt(enc1); err == nil {
		t.Fatalf("wrong key must not decrypt")
	}
}

func TestNewWebhookCipherRejectsInvalidKeys(t *testing.T) {
	for _, key := range []string{"", "abc", strings.Repeat("0", 63), strings.Repeat("0", 65), strings.Repeat("z", 64)} {
		if _, err := NewWebhookCipher(key); err == nil {
			t.Errorf("NewWebhookCipher(%q) should fail", key)
		}
	}
}

func TestSignWebhookChangesWithEveryInput(t *testing.T) {
	base := SignWebhook("whsec_a", "1700000000", []byte(`{"event_id":"evt_1"}`))
	if len(base) != 64 || strings.Trim(base, "0123456789abcdef") != "" {
		t.Fatalf("signature must be 64 lowercase hex chars: %q", base)
	}
	cases := []struct {
		name             string
		secret, ts, body string
	}{
		{"secret", "whsec_b", "1700000000", `{"event_id":"evt_1"}`},
		{"timestamp", "whsec_a", "1700000001", `{"event_id":"evt_1"}`},
		{"body", "whsec_a", "1700000000", `{"event_id":"evt_2"}`},
	}
	for _, tc := range cases {
		if got := SignWebhook(tc.secret, tc.ts, []byte(tc.body)); got == base {
			t.Errorf("signature did not change with %s", tc.name)
		}
	}
}

func TestValidateWebhookURL(t *testing.T) {
	allowed := []string{
		"https://example.com/hooks/payment",
		"https://example.com:8443/hook?source=pc",
		"http://localhost:8080/hook",
		"http://127.0.0.1:8080/hook",
		"http://[::1]:9000/hook",
	}
	for _, raw := range allowed {
		if _, err := validateWebhookURL(raw); err != nil {
			t.Errorf("validateWebhookURL(%q) unexpected error: %v", raw, err)
		}
	}
	bad := []string{
		"",
		"   ",
		"example.com/hook",
		"ftp://example.com/hook",
		"http://example.com/hook",
		"http://10.0.0.1/hook",
		"http://localhost.evil.com/hook",
		"https://user:pass@example.com/hook",
		"https://example.com/hook#frag",
		"javascript:alert(1)",
		"https://example.com/" + strings.Repeat("a", 2100),
	}
	for _, raw := range bad {
		if _, err := validateWebhookURL(raw); err == nil {
			t.Errorf("validateWebhookURL(%q) should be rejected", raw)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("支付成功", 2); got != "支付" {
		t.Fatalf("truncateRunes runes = %q, want 支付", got)
	}
	if got := truncateRunes("short", 10); got != "short" {
		t.Fatalf("truncateRunes short = %q", got)
	}
	if got := truncateRunes("short", 0); got != "" {
		t.Fatalf("truncateRunes max0 = %q", got)
	}
}
