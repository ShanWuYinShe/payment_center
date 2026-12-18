package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

type outboxListResp struct {
	Events       []domain.OutboxEventRecord `json:"events"`
	NextBeforeID *int64                     `json:"next_before_id"`
}

func TestOutboxAdminQueriesAndReplay(t *testing.T) {
	env := newAPIEnv(t)

	// 准备一个带 API Key 的租户与总是失败的 Webhook 接收端。
	status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": "outbox_app", "name": "Outbox Admin App"})
	if status != http.StatusCreated {
		t.Fatalf("create app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "POST", "/v1/admin/apps/outbox_app/keys", adminHeaders(), nil)
	if status != http.StatusCreated {
		t.Fatalf("issue key status=%d body=%s", status, body)
	}
	key := decode[keyResp](t, body)
	auth := bearer(key.APIKey)

	createOrder := func(outTradeNo string, amountFen int64) orderResp {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/payment-orders", auth, map[string]any{
			"out_trade_no": outTradeNo, "account_ref": "acct_outbox", "provider": "mock", "amount_fen": amountFen,
		})
		if status != http.StatusCreated {
			t.Fatalf("create order %s status=%d body=%s", outTradeNo, status, body)
		}
		return decode[orderResp](t, body)
	}
	pay := func(orderID string) {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/mock/pay/"+orderID, nil, nil)
		if status != http.StatusOK {
			t.Fatalf("mock pay %s status=%d body=%s", orderID, status, body)
		}
	}
	process := func() int {
		t.Helper()
		n, err := env.svc.ProcessDueWebhooks(dbCtx(t))
		if err != nil {
			t.Fatalf("ProcessDueWebhooks: %v", err)
		}
		return n
	}

	recvFail := newWebhookReceiver(0, true)
	srvFail := httptest.NewServer(recvFail)
	defer srvFail.Close()
	status, body = env.do(t, "PUT", "/v1/admin/apps/outbox_app/webhook", adminHeaders(), map[string]any{"url": srvFail.URL})
	if status != http.StatusOK {
		t.Fatalf("configure failing webhook status=%d body=%s", status, body)
	}
	deadOrder := createOrder("outbox-dead-order", 500)
	pay(deadOrder.ID)
	for i := 1; i <= 3; i++ {
		if n := process(); n != 1 {
			t.Fatalf("dead-letter attempt %d processed=%d want 1", i, n)
		}
		if i < 3 {
			time.Sleep(40 * time.Millisecond)
		}
	}
	gotFail := recvFail.snapshot()
	if len(gotFail) != 3 {
		t.Fatalf("failing receiver got %d calls, want 3", len(gotFail))
	}
	var deadEnvelope domain.OutboxEventEnvelope
	if err := json.Unmarshal(gotFail[0].Body, &deadEnvelope); err != nil || deadEnvelope.EventID == "" || deadEnvelope.AppID != "outbox_app" || deadEnvelope.Type != "payment.succeeded" {
		t.Fatalf("unexpected dead event envelope: %+v err=%v", deadEnvelope, err)
	}

	// 切换到成功接收端；先产生一条 delivered 事件，用于查询/不可重放断言。
	recvOK := newWebhookReceiver(0, false)
	srvOK := httptest.NewServer(recvOK)
	defer srvOK.Close()
	status, body = env.do(t, "PUT", "/v1/admin/apps/outbox_app/webhook", adminHeaders(), map[string]any{"url": srvOK.URL})
	if status != http.StatusOK {
		t.Fatalf("configure success webhook status=%d body=%s", status, body)
	}
	hookOK := decode[issuedWebhookResp](t, body)
	deliveredOrder := createOrder("outbox-delivered-order", 700)
	pay(deliveredOrder.ID)
	if n := process(); n != 1 {
		t.Fatalf("deliver second order event processed=%d want 1", n)
	}
	gotOK := recvOK.snapshot()
	if len(gotOK) != 1 {
		t.Fatalf("success receiver got %d calls, want 1", len(gotOK))
	}
	verifyWebhookSignature(t, hookOK.Secret, gotOK[0])
	var deliveredEnvelope domain.OutboxEventEnvelope
	if err := json.Unmarshal(gotOK[0].Body, &deliveredEnvelope); err != nil || deliveredEnvelope.EventID == deadEnvelope.EventID || deliveredEnvelope.AppID != "outbox_app" {
		t.Fatalf("unexpected delivered event envelope: %+v err=%v", deliveredEnvelope, err)
	}

	// 鉴权：列表/重放均需要 Admin Token。
	status, body = env.do(t, "GET", "/v1/admin/outbox-events", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "POST", "/v1/admin/outbox-events/"+deadEnvelope.EventID+"/replay", auth, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")

	list := func(query string) (outboxListResp, []byte) {
		t.Helper()
		status, body := env.do(t, "GET", "/v1/admin/outbox-events"+query, adminHeaders(), nil)
		if status != http.StatusOK {
			t.Fatalf("list outbox %q status=%d body=%s", query, status, body)
		}
		return decode[outboxListResp](t, body), body
	}

	// 第一页（limit=1）：最新的是 delivered 事件，next_before_id 指向它自己的 ID。
	page1, rawPage1 := list("?app_id=outbox_app&limit=1")
	if len(page1.Events) != 1 || page1.Events[0].EventID != deliveredEnvelope.EventID || page1.Events[0].Status != domain.OutboxStatusDelivered {
		t.Fatalf("unexpected outbox page1: %+v", page1)
	}
	first := page1.Events[0]
	if first.ID <= 0 || first.AppID != "outbox_app" || first.EventType != domain.EventPaymentSucceeded || first.AggregateID != deliveredOrder.ID || first.Attempts != 1 || first.LastError != "" || first.DeliveredAt == nil || first.ReplayCount != 0 || first.LastReplayedAt != nil || first.NextAttemptAt.IsZero() || first.CreatedAt.IsZero() {
		t.Fatalf("unexpected delivered outbox record: %+v", first)
	}
	var firstPayload domain.OutboxEventEnvelope
	if err := json.Unmarshal(first.Payload, &firstPayload); err != nil || firstPayload.EventID != first.EventID || firstPayload.AppID != "outbox_app" || firstPayload.Type != domain.EventPaymentSucceeded {
		t.Fatalf("unexpected outbox payload: %+v err=%v", firstPayload, err)
	}
	if page1.NextBeforeID == nil || *page1.NextBeforeID != first.ID {
		t.Fatalf("page1 next_before_id = %v, want %d", page1.NextBeforeID, first.ID)
	}
	if strings.Contains(string(rawPage1), hookOK.Secret) || strings.Contains(string(rawPage1), "whsec_") {
		t.Fatalf("outbox admin list leaked webhook secret")
	}

	// 第二页：老的是 dead 事件，无更多数据。
	page2, _ := list("?app_id=outbox_app&limit=1&before_id=" + strconv.FormatInt(*page1.NextBeforeID, 10))
	if len(page2.Events) != 1 || page2.Events[0].EventID != deadEnvelope.EventID || page2.Events[0].Status != domain.OutboxStatusDead || page2.Events[0].Attempts != 3 || !strings.Contains(page2.Events[0].LastError, "HTTP 500") || page2.NextBeforeID != nil {
		t.Fatalf("unexpected outbox page2: %+v", page2)
	}
	if len(page2.Events[0].Payload) == 0 {
		t.Fatalf("dead outbox record missing payload")
	}

	// 过滤条件与空结果。
	deadList, _ := list("?status=dead&app_id=outbox_app")
	if len(deadList.Events) != 1 || deadList.Events[0].EventID != deadEnvelope.EventID {
		t.Fatalf("status=dead filter returned unexpected events: %+v", deadList)
	}
	deliveredList, _ := list("?status=delivered")
	if len(deliveredList.Events) != 1 || deliveredList.Events[0].EventID != deliveredEnvelope.EventID {
		t.Fatalf("status=delivered filter returned unexpected events: %+v", deliveredList)
	}
	byEventType, _ := list("?event_type=payment.succeeded&app_id=outbox_app")
	if len(byEventType.Events) != 2 {
		t.Fatalf("event_type filter returned %d events, want 2", len(byEventType.Events))
	}
	byAggregate, _ := list("?aggregate_id=" + deadOrder.ID)
	if len(byAggregate.Events) != 1 || byAggregate.Events[0].EventID != deadEnvelope.EventID {
		t.Fatalf("aggregate_id filter returned unexpected events: %+v", byAggregate)
	}
	emptyList, rawEmpty := list("?app_id=other_app")
	if emptyList.Events == nil || len(emptyList.Events) != 0 || emptyList.NextBeforeID != nil || !strings.Contains(string(rawEmpty), "\"events\":[]") {
		t.Fatalf("empty outbox list should encode events as []: %s", rawEmpty)
	}

	for _, q := range []string{"?status=weird", "?event_type=foo", "?app_id=Bad-ID", "?aggregate_id=bad/id", "?before_id=abc", "?before_id=0", "?limit=0", "?limit=101", "?limit=abc"} {
		status, body := env.do(t, "GET", "/v1/admin/outbox-events"+q, adminHeaders(), nil)
		expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	}

	// 重放前置校验：未知/非法事件、非 dead 事件。
	status, body = env.do(t, "POST", "/v1/admin/outbox-events/evt_"+strings.Repeat("0", 24)+"/replay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "outbox_event_not_found")
	status, body = env.do(t, "POST", "/v1/admin/outbox-events/not-an-event/replay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "POST", "/v1/admin/outbox-events/"+deliveredEnvelope.EventID+"/replay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusConflict, "outbox_not_replayable")

	// 并发重放 dead 事件：行锁保证只有一个请求成功，其余 409。
	const n = 5
	type replayResult struct {
		status int
		body   []byte
		err    error
	}
	start := make(chan struct{})
	results := make(chan replayResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodPost, env.base+"/v1/admin/outbox-events/"+deadEnvelope.EventID+"/replay", nil)
			if err != nil {
				results <- replayResult{err: err}
				return
			}
			req.Header.Set("X-Admin-Token", "test-admin-token")
			resp, err := env.client.Do(req)
			if err != nil {
				results <- replayResult{err: err}
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				results <- replayResult{err: err}
				return
			}
			results <- replayResult{status: resp.StatusCode, body: b}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var replayBody []byte
	count200, count409 := 0, 0
	for res := range results {
		if res.err != nil {
			t.Fatalf("concurrent replay request error: %v", res.err)
		}
		switch res.status {
		case http.StatusOK:
			count200++
			replayBody = res.body
		case http.StatusConflict:
			count409++
			envErr := decode[errorEnvelope](t, res.body)
			if envErr.Error.Code != "outbox_not_replayable" {
				t.Errorf("concurrent replay 409 code=%q, want outbox_not_replayable", envErr.Error.Code)
			}
		default:
			t.Errorf("concurrent replay unexpected status=%d body=%s", res.status, res.body)
		}
	}
	if count200 != 1 || count409 != n-1 {
		t.Fatalf("concurrent replay statuses: 200=%d 409=%d, want 1/%d", count200, count409, n-1)
	}
	replayed := decode[domain.OutboxEventRecord](t, replayBody)
	if replayed.EventID != deadEnvelope.EventID || replayed.AppID != "outbox_app" || replayed.Status != domain.OutboxStatusPending || replayed.Attempts != 0 || replayed.LastError != "" || replayed.DeliveredAt != nil || replayed.ReplayCount != 1 || replayed.LastReplayedAt == nil || replayed.AggregateID != deadOrder.ID || replayed.EventType != domain.EventPaymentSucceeded {
		t.Fatalf("unexpected replayed outbox record: %+v", replayed)
	}
	var replayPayload domain.OutboxEventEnvelope
	if err := json.Unmarshal(replayed.Payload, &replayPayload); err != nil || replayPayload.EventID != deadEnvelope.EventID || replayPayload.AppID != "outbox_app" {
		t.Fatalf("replay changed payload/envelope: %+v err=%v", replayPayload, err)
	}

	// worker 投递重放事件：使用当前（新）端点 secret，event_id/payload 保持原样。
	if n := process(); n != 1 {
		t.Fatalf("process replayed event processed=%d want 1", n)
	}
	gotOK = recvOK.snapshot()
	if len(gotOK) != 2 {
		t.Fatalf("success receiver got %d calls after replay, want 2", len(gotOK))
	}
	verifyWebhookSignature(t, hookOK.Secret, gotOK[1])
	var replayedEnvelope domain.OutboxEventEnvelope
	if err := json.Unmarshal(gotOK[1].Body, &replayedEnvelope); err != nil || replayedEnvelope.EventID != deadEnvelope.EventID || replayedEnvelope.AppID != "outbox_app" || replayedEnvelope.Type != domain.EventPaymentSucceeded {
		t.Fatalf("unexpected delivered replay envelope: %+v err=%v", replayedEnvelope, err)
	}
	if orderID, _ := replayedEnvelope.Data["order_id"].(string); orderID != deadOrder.ID {
		t.Fatalf("replayed event order_id = %q, want %q", replayedEnvelope.Data["order_id"], deadOrder.ID)
	}
	if !bytes.Equal(gotOK[1].Body, gotFail[0].Body) {
		t.Fatalf("replayed delivery body differs from original dead delivery body")
	}

	// 重放成功后记录 delivered/attempts=1/replay_count=1，payload 不变；再次重放被拒。
	afterList, _ := list("?aggregate_id=" + deadOrder.ID)
	if len(afterList.Events) != 1 {
		t.Fatalf("after replay aggregate filter returned %d events, want 1", len(afterList.Events))
	}
	after := afterList.Events[0]
	if after.EventID != deadEnvelope.EventID || after.Status != domain.OutboxStatusDelivered || after.Attempts != 1 || after.ReplayCount != 1 || after.LastReplayedAt == nil || after.DeliveredAt == nil || after.LastError != "" || after.AggregateID != deadOrder.ID {
		t.Fatalf("unexpected outbox record after replay delivery: %+v", after)
	}
	if string(after.Payload) != string(replayed.Payload) {
		t.Fatalf("outbox payload changed after replay delivery")
	}
	status, body = env.do(t, "POST", "/v1/admin/outbox-events/"+deadEnvelope.EventID+"/replay", adminHeaders(), nil)
	expectError(t, status, body, http.StatusConflict, "outbox_not_replayable")
	time.Sleep(30 * time.Millisecond)
	if n := process(); n != 0 || recvOK.callCount() != 2 {
		t.Fatalf("replayed event unexpectedly redelivered: processed=%d calls=%d", n, recvOK.callCount())
	}
}
