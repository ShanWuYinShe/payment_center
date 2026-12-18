package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/api"
	"github.com/ShanWuYinShe/payment_center/internal/config"
	"github.com/ShanWuYinShe/payment_center/internal/provider"
	"github.com/ShanWuYinShe/payment_center/internal/service"
	"github.com/ShanWuYinShe/payment_center/internal/store"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer st.Close()
	mock := &provider.Mock{Enabled: cfg.MockPayEnabled, PublicBaseURL: cfg.PublicBaseURL}
	webhookCipher, err := service.NewWebhookCipher(cfg.WebhookEncryptionKey)
	if err != nil {
		log.Fatalf("webhook cipher: %v", err)
	}
	svc := service.New(st, []provider.Provider{mock}, service.Options{
		MinAmountFen: cfg.OrderMinAmountFen, MaxAmountFen: cfg.OrderMaxAmountFen,
		DefaultTTL: cfg.OrderTTL, MockPayEnabled: cfg.MockPayEnabled,
		WebhookCipher: webhookCipher, WebhookMaxAttempts: cfg.WebhookMaxAttempts,
		WebhookDeliveryTimeout: cfg.WebhookDeliveryTimeout,
		PublicBaseURL:          cfg.PublicBaseURL, WechatAPIBase: cfg.WechatAPIBase, AlipayGateway: cfg.AlipayGateway,
	})
	var workerWG sync.WaitGroup
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		svc.RunWebhookWorker(ctx, cfg.WebhookPollInterval)
	}()
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.New(cfg, svc),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		log.Printf("payment_center listening on %s (mock_pay_enabled=%v, admin_enabled=%v, webhook_poll=%s)", cfg.HTTPAddr, cfg.MockPayEnabled, cfg.AdminToken != "", cfg.WebhookPollInterval)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("http server error: %v", err)
			stop()
		}
	}()
	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	workerWG.Wait()
}
