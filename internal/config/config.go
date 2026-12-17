package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是 payment_center 的运行配置（全部来自环境变量，不落库、不写日志）。
type Config struct {
	HTTPAddr          string
	DatabaseURL       string
	PublicBaseURL     string
	AdminToken        string
	MockPayEnabled    bool
	OrderMinAmountFen int64
	OrderMaxAmountFen int64
	OrderTTL          time.Duration
}

const (
	defaultHTTPAddr          = ":8080"
	defaultOrderMinAmountFen = 1
	defaultOrderMaxAmountFen = 100000000
	defaultOrderTTLSeconds   = 900
	minOrderTTLSeconds       = 60
	maxOrderTTLSeconds       = 86400
)

// Load 从环境变量读取配置并对非法值报错。
func Load() (*Config, error) {
	db := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if db == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}
	addr := strings.TrimSpace(os.Getenv("PAYMENT_CENTER_ADDR"))
	if addr == "" {
		addr = defaultHTTPAddr
	}
	publicURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL")), "/")
	if publicURL == "" {
		if strings.HasPrefix(addr, ":") {
			publicURL = "http://127.0.0.1" + addr
		} else {
			publicURL = "http://" + addr
		}
	}
	if !strings.HasPrefix(publicURL, "http://") && !strings.HasPrefix(publicURL, "https://") {
		return nil, fmt.Errorf("PUBLIC_BASE_URL must start with http:// or https://")
	}
	minAmount, err := envInt64("ORDER_MIN_AMOUNT_FEN", defaultOrderMinAmountFen)
	if err != nil {
		return nil, err
	}
	maxAmount, err := envInt64("ORDER_MAX_AMOUNT_FEN", defaultOrderMaxAmountFen)
	if err != nil {
		return nil, err
	}
	if minAmount <= 0 || maxAmount < minAmount {
		return nil, fmt.Errorf("ORDER_MIN_AMOUNT_FEN/ORDER_MAX_AMOUNT_FEN invalid")
	}
	ttlSeconds, err := envInt64("ORDER_TTL_SECONDS", defaultOrderTTLSeconds)
	if err != nil {
		return nil, err
	}
	if ttlSeconds < minOrderTTLSeconds || ttlSeconds > maxOrderTTLSeconds {
		return nil, fmt.Errorf("ORDER_TTL_SECONDS must be between %d and %d", minOrderTTLSeconds, maxOrderTTLSeconds)
	}
	mock, err := envBool("MOCK_PAY_ENABLED", false)
	if err != nil {
		return nil, err
	}
	return &Config{
		HTTPAddr:          addr,
		DatabaseURL:       db,
		PublicBaseURL:     publicURL,
		AdminToken:        strings.TrimSpace(os.Getenv("ADMIN_TOKEN")),
		MockPayEnabled:    mock,
		OrderMinAmountFen: minAmount,
		OrderMaxAmountFen: maxAmount,
		OrderTTL:          time.Duration(ttlSeconds) * time.Second,
	}, nil
}

func envInt64(key string, fallback int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return v, nil
}

func envBool(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean", key)
	}
	return v, nil
}
