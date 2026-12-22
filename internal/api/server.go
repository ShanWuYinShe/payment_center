package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/config"
	"github.com/ShanWuYinShe/payment_center/internal/domain"
	"github.com/ShanWuYinShe/payment_center/internal/service"
)

// Server 暴露 payment_center 的 HTTP API。
type Server struct {
	cfg *config.Config
	svc *service.Service
}

// New 构建带路由、鉴权与访问日志的 HTTP handler。
func New(cfg *config.Config, svc *service.Service) http.Handler {
	s := &Server{cfg: cfg, svc: svc}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("POST /v1/admin/apps", s.adminOnly(s.handleCreateApp))
	mux.HandleFunc("GET /v1/admin/apps", s.adminOnly(s.handleListApps))
	mux.HandleFunc("GET /v1/admin/apps/{appID}", s.adminOnly(s.handleGetApp))
	mux.HandleFunc("PATCH /v1/admin/apps/{appID}", s.adminOnly(s.handleUpdateAppStatus))
	mux.HandleFunc("POST /v1/admin/apps/{appID}/keys", s.adminOnly(s.handleIssueAPIKey))
	mux.HandleFunc("GET /v1/admin/apps/{appID}/keys", s.adminOnly(s.handleListAPIKeys))
	mux.HandleFunc("POST /v1/admin/apps/{appID}/keys/{keyID}/revoke", s.adminOnly(s.handleRevokeAPIKey))
	mux.HandleFunc("PUT /v1/admin/apps/{appID}/webhook", s.adminOnly(s.handleConfigureWebhook))
	mux.HandleFunc("DELETE /v1/admin/apps/{appID}/webhook", s.adminOnly(s.handleDeleteWebhook))
	mux.HandleFunc("GET /v1/admin/apps/{appID}/channels", s.adminOnly(s.handleListChannels))
	mux.HandleFunc("PUT /v1/admin/apps/{appID}/channels/{provider}", s.adminOnly(s.handlePutChannel))
	mux.HandleFunc("DELETE /v1/admin/apps/{appID}/channels/{provider}", s.adminOnly(s.handleDeleteChannel))
	mux.HandleFunc("POST /v1/callbacks/wechat/{appID}/payment", s.wechatCallbackHandler("payment"))
	mux.HandleFunc("POST /v1/callbacks/wechat/{appID}/refund", s.wechatCallbackHandler("refund"))
	mux.HandleFunc("POST /v1/callbacks/alipay/{appID}/notify", s.alipayCallbackHandler())
	mux.HandleFunc("GET /v1/admin/outbox-events", s.adminOnly(s.handleListOutboxEvents))
	mux.HandleFunc("POST /v1/admin/outbox-events/{eventID}/replay", s.adminOnly(s.handleReplayOutboxEvent))
	mux.HandleFunc("GET /v1/admin/callback-notifications", s.adminOnly(s.handleListCallbackNotifications))
	mux.HandleFunc("GET /v1/admin/callback-notifications/{id}", s.adminOnly(s.handleGetCallbackNotification))
	mux.HandleFunc("POST /v1/payment-orders", s.appAuth(s.handleCreateOrder))
	mux.HandleFunc("GET /v1/payment-orders", s.appAuth(s.handleGetOrderByOutTradeNo))
	mux.HandleFunc("GET /v1/payment-orders/{id}", s.appAuth(s.handleGetOrder))
	mux.HandleFunc("POST /v1/payment-orders/{id}/close", s.appAuth(s.handleCloseOrder))
	mux.HandleFunc("POST /v1/mock/pay/{id}", s.handleMockPay)
	mux.HandleFunc("POST /v1/refunds", s.appAuth(s.handleCreateRefund))
	mux.HandleFunc("GET /v1/refunds/{id}", s.appAuth(s.handleGetRefund))
	return withAccessLog(mux)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "payment_center"})
}

func (s *Server) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminToken == "" {
			writeError(w, http.StatusForbidden, "admin_disabled", "admin API is disabled")
			return
		}
		got := r.Header.Get("X-Admin-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.AdminToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid admin token")
			return
		}
		next(w, r)
	}
}

type appHandler func(http.ResponseWriter, *http.Request, *domain.App)

func (s *Server) appAuth(next appHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		app, err := s.svc.AuthenticateAPIKey(r.Context(), token)
		if err != nil {
			s.writeServiceError(w, r, err)
			return
		}
		next(w, r, app)
	}
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

type createAppRequest struct {
	AppID string `json:"app_id"`
	Name  string `json:"name"`
}

func (s *Server) handleCreateApp(w http.ResponseWriter, r *http.Request) {
	var req createAppRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	app, err := s.svc.CreateApp(r.Context(), req.AppID, req.Name)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, app)
}

func (s *Server) handleIssueAPIKey(w http.ResponseWriter, r *http.Request) {
	appID := r.PathValue("appID")
	issued, err := s.svc.IssueAPIKey(r.Context(), appID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, issued)
}
func (s *Server) handleListApps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.svc.ListApps(r.Context())
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": apps})
}

func (s *Server) handleGetApp(w http.ResponseWriter, r *http.Request) {
	app, err := s.svc.GetApp(r.Context(), r.PathValue("appID"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, app)
}

type updateAppStatusRequest struct {
	Status string `json:"status"`
}

func (s *Server) handleUpdateAppStatus(w http.ResponseWriter, r *http.Request) {
	var req updateAppStatusRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	app, err := s.svc.SetAppStatus(r.Context(), r.PathValue("appID"), req.Status)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, app)
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.svc.ListAPIKeys(r.Context(), r.PathValue("appID"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.svc.RevokeAPIKey(r.Context(), r.PathValue("appID"), r.PathValue("keyID"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, key)
}

type configureWebhookRequest struct {
	URL string `json:"url"`
}

func (s *Server) handleConfigureWebhook(w http.ResponseWriter, r *http.Request) {
	var req configureWebhookRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	issued, err := s.svc.ConfigureWebhook(r.Context(), r.PathValue("appID"), req.URL)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, issued)
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RemoveWebhook(r.Context(), r.PathValue("appID")); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	channels, err := s.svc.ListChannels(r.Context(), r.PathValue("appID"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": channels})
}

func (s *Server) handlePutChannel(w http.ResponseWriter, r *http.Request) {
	providerName := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	var (
		meta *service.ChannelMetadata
		err  error
	)
	switch providerName {
	case domain.ProviderWechat:
		var req service.WechatChannelInput
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
			return
		}
		meta, err = s.svc.ConfigureWechatChannel(r.Context(), r.PathValue("appID"), req)
	case domain.ProviderAlipay:
		var req service.AlipayChannelInput
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
			return
		}
		meta, err = s.svc.ConfigureAlipayChannel(r.Context(), r.PathValue("appID"), req)
	default:
		writeError(w, http.StatusBadRequest, "invalid_provider", "provider is not supported")
		return
	}
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.RemoveChannel(r.Context(), r.PathValue("appID"), r.PathValue("provider")); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) wechatCallbackHandler(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID := r.PathValue("appID")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "FAIL", "message": "处理失败"})
			return
		}
		headers := map[string]string{
			"Wechatpay-Timestamp": r.Header.Get("Wechatpay-Timestamp"),
			"Wechatpay-Nonce":     r.Header.Get("Wechatpay-Nonce"),
			"Wechatpay-Signature": r.Header.Get("Wechatpay-Signature"),
			"Wechatpay-Serial":    r.Header.Get("Wechatpay-Serial"),
		}
		if kind == "refund" {
			err = s.svc.HandleWechatRefundNotify(r.Context(), appID, headers, body)
		} else {
			err = s.svc.HandleWechatPaymentNotify(r.Context(), appID, headers, body)
		}
		if err != nil {
			log.Printf("[wechat callback] app=%s kind=%s rejected: %v", appID, kind, err)
			status := http.StatusBadRequest
			if errors.Is(err, domain.ErrProviderUnavailable) {
				status = http.StatusServiceUnavailable
			}
			writeJSON(w, status, map[string]string{"code": "FAIL", "message": "处理失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"code": "SUCCESS", "message": "成功"})
	}
}

func (s *Server) alipayCallbackHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		appID := r.PathValue("appID")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		rawBody, err := io.ReadAll(r.Body)
		if err != nil {
			log.Printf("[alipay callback] app=%s rejected: body read failed", appID)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("failure"))
			return
		}
		form, err := url.ParseQuery(string(rawBody))
		if err != nil {
			log.Printf("[alipay callback] app=%s rejected: form parse failed", appID)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("failure"))
			return
		}
		err = s.svc.HandleAlipayNotify(r.Context(), appID, form, rawBody)
		if err != nil {
			log.Printf("[alipay callback] app=%s rejected: %v", appID, err)
			status := http.StatusBadRequest
			if errors.Is(err, domain.ErrProviderUnavailable) {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(status)
			_, _ = w.Write([]byte("failure"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("success"))
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (s *Server) handleListOutboxEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be an integer between 1 and 100")
			return
		}
		limit = v
	}
	var beforeID int64
	if raw := strings.TrimSpace(q.Get("before_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "before_id must be a positive integer")
			return
		}
		beforeID = v
	}
	records, nextBeforeID, err := s.svc.ListOutboxEvents(r.Context(), service.OutboxFilter{
		AppID: q.Get("app_id"), Status: q.Get("status"), EventType: q.Get("event_type"),
		AggregateID: q.Get("aggregate_id"), BeforeID: beforeID, Limit: limit,
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": records, "next_before_id": nextBeforeID})
}

func (s *Server) handleListCallbackNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100 {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be an integer between 1 and 100")
			return
		}
		limit = v
	}
	var beforeID int64
	if raw := strings.TrimSpace(q.Get("before_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1 {
			writeError(w, http.StatusBadRequest, "invalid_request", "before_id must be a positive integer")
			return
		}
		beforeID = v
	}
	records, nextBeforeID, err := s.svc.ListCallbackNotifications(r.Context(), service.CallbackAuditFilter{
		AppID: q.Get("app_id"), Provider: q.Get("provider"), Kind: q.Get("kind"), Outcome: q.Get("outcome"),
		OrderID: q.Get("order_id"), BeforeID: beforeID, Limit: limit,
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": records, "next_before_id": nextBeforeID})
}

func (s *Server) handleGetCallbackNotification(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_request", "id must be a positive integer")
		return
	}
	record, err := s.svc.GetCallbackNotification(r.Context(), id)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (s *Server) handleReplayOutboxEvent(w http.ResponseWriter, r *http.Request) {
	record, err := s.svc.ReplayOutboxEvent(r.Context(), r.PathValue("eventID"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, record)
}

type createOrderRequest struct {
	OutTradeNo       string          `json:"out_trade_no"`
	AccountRef       string          `json:"account_ref"`
	Provider         string          `json:"provider"`
	AmountFen        int64           `json:"amount_fen"`
	Currency         string          `json:"currency"`
	Description      string          `json:"description"`
	ExpiresInSeconds int             `json:"expires_in_seconds"`
	Metadata         json.RawMessage `json:"metadata"`
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request, app *domain.App) {
	var req createOrderRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	order, created, err := s.svc.CreateOrder(r.Context(), app.ID, service.CreateOrderInput{
		OutTradeNo: req.OutTradeNo, AccountRef: req.AccountRef, Provider: req.Provider,
		AmountFen: req.AmountFen, Currency: req.Currency, Description: req.Description,
		ExpiresInSeconds: req.ExpiresInSeconds, Metadata: req.Metadata, PayerIP: clientIP(r),
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, order)
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request, app *domain.App) {
	order, err := s.svc.GetOrder(r.Context(), app.ID, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleGetOrderByOutTradeNo(w http.ResponseWriter, r *http.Request, app *domain.App) {
	outTradeNo := r.URL.Query().Get("out_trade_no")
	if strings.TrimSpace(outTradeNo) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "out_trade_no query parameter is required")
		return
	}
	order, err := s.svc.GetOrderByOutTradeNo(r.Context(), app.ID, outTradeNo)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleCloseOrder(w http.ResponseWriter, r *http.Request, app *domain.App) {
	order, err := s.svc.CloseOrder(r.Context(), app.ID, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleMockPay(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.MockPayEnabled {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	order, _, err := s.svc.MockPay(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, order)
}

type createRefundRequest struct {
	OrderID     string `json:"order_id"`
	AppRefundNo string `json:"app_refund_no"`
	AmountFen   int64  `json:"amount_fen"`
	Reason      string `json:"reason"`
}

func (s *Server) handleCreateRefund(w http.ResponseWriter, r *http.Request, app *domain.App) {
	var req createRefundRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request body")
		return
	}
	refund, created, err := s.svc.CreateRefund(r.Context(), app.ID, service.CreateRefundInput{
		OrderID: req.OrderID, AppRefundNo: req.AppRefundNo, AmountFen: req.AmountFen, Reason: req.Reason,
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, refund)
}

func (s *Server) handleGetRefund(w http.ResponseWriter, r *http.Request, app *domain.App) {
	refund, err := s.svc.GetRefund(r.Context(), app.ID, r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, refund)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON object")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	type spec struct {
		status int
		code   string
		msg    string
	}
	var sp spec
	switch {
	case errors.Is(err, domain.ErrInvalidRequest):
		sp = spec{http.StatusBadRequest, "invalid_request", err.Error()}
	case errors.Is(err, domain.ErrInvalidAmount):
		sp = spec{http.StatusBadRequest, "invalid_amount", err.Error()}
	case errors.Is(err, domain.ErrInvalidCurrency):
		sp = spec{http.StatusBadRequest, "invalid_currency", err.Error()}
	case errors.Is(err, domain.ErrInvalidProvider):
		sp = spec{http.StatusBadRequest, "invalid_provider", err.Error()}
	case errors.Is(err, domain.ErrProviderUnavailable):
		sp = spec{http.StatusServiceUnavailable, "provider_unavailable", "provider is unavailable"}
	case errors.Is(err, domain.ErrProviderError):
		log.Printf("provider error %s %s: %v", r.Method, r.URL.Path, err)
		sp = spec{http.StatusBadGateway, "provider_error", "provider request failed"}
	case errors.Is(err, domain.ErrUnauthorized):
		sp = spec{http.StatusUnauthorized, "unauthorized", "unauthorized"}
	case errors.Is(err, domain.ErrForbidden):
		sp = spec{http.StatusForbidden, "forbidden", "forbidden"}
	case errors.Is(err, domain.ErrAdminDisabled):
		sp = spec{http.StatusForbidden, "admin_disabled", "admin API is disabled"}
	case errors.Is(err, domain.ErrAppNotFound):
		sp = spec{http.StatusNotFound, "app_not_found", "app not found"}
	case errors.Is(err, domain.ErrAppExists):
		sp = spec{http.StatusConflict, "app_exists", "app already exists"}
	case errors.Is(err, domain.ErrKeyExists):
		sp = spec{http.StatusConflict, "key_exists", "api key already exists"}
	case errors.Is(err, domain.ErrWebhookUnavailable):
		sp = spec{http.StatusServiceUnavailable, "webhook_unavailable", "webhook service is unavailable"}
	case errors.Is(err, domain.ErrWebhookNotFound):
		sp = spec{http.StatusNotFound, "webhook_not_found", "webhook endpoint not found"}
	case errors.Is(err, domain.ErrOutboxEventNotFound):
		sp = spec{http.StatusNotFound, "outbox_event_not_found", "outbox event not found"}
	case errors.Is(err, domain.ErrCallbackNotificationNotFound):
		sp = spec{http.StatusNotFound, "callback_notification_not_found", "callback notification not found"}
	case errors.Is(err, domain.ErrOutboxNotReplayable):
		sp = spec{http.StatusConflict, "outbox_not_replayable", "only dead outbox events can be replayed"}
	case errors.Is(err, domain.ErrAppDisabled):
		sp = spec{http.StatusConflict, "app_disabled", "app is disabled"}
	case errors.Is(err, domain.ErrKeyNotFound):
		sp = spec{http.StatusNotFound, "key_not_found", "api key not found"}
	case errors.Is(err, domain.ErrChannelNotFound):
		sp = spec{http.StatusNotFound, "channel_not_found", "channel config not found"}
	case errors.Is(err, domain.ErrNotifyValidation):
		sp = spec{http.StatusBadRequest, "notify_validation_failed", "notification validation failed"}
	case errors.Is(err, domain.ErrMerchantMismatch):
		sp = spec{http.StatusBadRequest, "merchant_mismatch", "merchant mismatch"}
	case errors.Is(err, domain.ErrAmountMismatch):
		sp = spec{http.StatusBadRequest, "amount_mismatch", "amount mismatch"}
	case errors.Is(err, domain.ErrOrderNotFound):
		sp = spec{http.StatusNotFound, "order_not_found", "order not found"}
	case errors.Is(err, domain.ErrOrderNotPending):
		sp = spec{http.StatusConflict, "order_not_pending", "order is not pending"}
	case errors.Is(err, domain.ErrOrderExpired):
		sp = spec{http.StatusConflict, "order_expired", "order is expired"}
	case errors.Is(err, domain.ErrOrderNotPaid):
		sp = spec{http.StatusConflict, "order_not_paid", "order is not paid"}
	case errors.Is(err, domain.ErrRefundNotFound):
		sp = spec{http.StatusNotFound, "refund_not_found", "refund not found"}
	case errors.Is(err, domain.ErrRefundInProgress):
		sp = spec{http.StatusConflict, "refund_in_progress", "another refund is processing"}
	case errors.Is(err, domain.ErrRefundExceedsAmount):
		sp = spec{http.StatusConflict, "refund_exceeds_amount", "refund amount exceeds refundable amount"}
	case errors.Is(err, domain.ErrRefundNotProcessing):
		sp = spec{http.StatusConflict, "refund_not_processing", "refund is not processing"}
	case errors.Is(err, domain.ErrIdempotencyConflict):
		sp = spec{http.StatusConflict, "idempotency_conflict", "idempotency key was used with different parameters"}
	default:
		log.Printf("internal error %s %s: %v", r.Method, r.URL.Path, err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeError(w, sp.status, sp.code, sp.msg)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		rec.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(rec, r)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, status, time.Since(start).Round(time.Millisecond))
	})
}
