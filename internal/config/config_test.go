package config

import (
	"testing"
	"time"
)

const validTestWebhookKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func setValidBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://u:p@127.0.0.1:5432/db?sslmode=disable")
	t.Setenv("PAYMENT_CENTER_ADDR", "")
	t.Setenv("PUBLIC_BASE_URL", "")
	t.Setenv("ADMIN_TOKEN", "")
	t.Setenv("MOCK_PAY_ENABLED", "")
	t.Setenv("ORDER_MIN_AMOUNT_FEN", "")
	t.Setenv("ORDER_MAX_AMOUNT_FEN", "")
	t.Setenv("ORDER_TTL_SECONDS", "")
	t.Setenv("WEBHOOK_ENCRYPTION_KEY", validTestWebhookKey)
	t.Setenv("WEBHOOK_MAX_ATTEMPTS", "")
	t.Setenv("WEBHOOK_POLL_INTERVAL_SECONDS", "")
	t.Setenv("WEBHOOK_DELIVERY_TIMEOUT_SECONDS", "")
}

func TestLoadWebhookDefaultsAndOverrides(t *testing.T) {
	setValidBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.WebhookEncryptionKey != validTestWebhookKey || cfg.WebhookMaxAttempts != 7 || cfg.WebhookPollInterval != 5*time.Second || cfg.WebhookDeliveryTimeout != 10*time.Second {
		t.Fatalf("unexpected webhook defaults: key_len=%d attempts=%d poll=%s timeout=%s", len(cfg.WebhookEncryptionKey), cfg.WebhookMaxAttempts, cfg.WebhookPollInterval, cfg.WebhookDeliveryTimeout)
	}
	if cfg.HTTPAddr != ":8080" || cfg.PublicBaseURL != "http://127.0.0.1:8080" || cfg.OrderTTL != 15*time.Minute || cfg.OrderMinAmountFen != 1 || cfg.OrderMaxAmountFen != 100000000 || cfg.MockPayEnabled {
		t.Fatalf("unexpected base defaults: %+v", cfg)
	}
	t.Setenv("WEBHOOK_MAX_ATTEMPTS", "3")
	t.Setenv("WEBHOOK_POLL_INTERVAL_SECONDS", "2")
	t.Setenv("WEBHOOK_DELIVERY_TIMEOUT_SECONDS", "4")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if cfg.WebhookMaxAttempts != 3 || cfg.WebhookPollInterval != 2*time.Second || cfg.WebhookDeliveryTimeout != 4*time.Second {
		t.Fatalf("unexpected webhook overrides: attempts=%d poll=%s timeout=%s", cfg.WebhookMaxAttempts, cfg.WebhookPollInterval, cfg.WebhookDeliveryTimeout)
	}
}

func TestLoadRejectsInvalidWebhookConfig(t *testing.T) {
	cases := []struct {
		name, key, attempts, poll, timeout string
	}{
		{"missing key", "", "", "", ""},
		{"short key", "abcd", "", "", ""},
		{"non hex key", "zz" + validTestWebhookKey[2:], "", "", ""},
		{"attempts zero", validTestWebhookKey, "0", "", ""},
		{"attempts too high", validTestWebhookKey, "21", "", ""},
		{"attempts non int", validTestWebhookKey, "x", "", ""},
		{"poll zero", validTestWebhookKey, "", "0", ""},
		{"poll too high", validTestWebhookKey, "", "301", ""},
		{"timeout zero", validTestWebhookKey, "", "", "0"},
		{"timeout too high", validTestWebhookKey, "", "", "61"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setValidBaseEnv(t)
			t.Setenv("WEBHOOK_ENCRYPTION_KEY", tc.key)
			t.Setenv("WEBHOOK_MAX_ATTEMPTS", tc.attempts)
			t.Setenv("WEBHOOK_POLL_INTERVAL_SECONDS", tc.poll)
			t.Setenv("WEBHOOK_DELIVERY_TIMEOUT_SECONDS", tc.timeout)
			if _, err := Load(); err == nil {
				t.Fatalf("Load should reject invalid webhook config")
			}
		})
	}
}
