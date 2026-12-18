package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ShanWuYinShe/payment_center/internal/domain"
)

type appListResp struct {
	Apps []domain.App `json:"apps"`
}

type apiKeyListResp struct {
	Keys []domain.APIKey `json:"keys"`
}

func TestTenantLifecycleAdminAPI(t *testing.T) {
	env := newAPIEnv(t)

	createApp := func(appID, name string) appResp {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/admin/apps", adminHeaders(), map[string]any{"app_id": appID, "name": name})
		if status != http.StatusCreated {
			t.Fatalf("create app %s status=%d body=%s", appID, status, body)
		}
		return decode[appResp](t, body)
	}
	createApp("life_app", "Lifecycle App")
	createApp("other_life_app", "Other Lifecycle App")

	// 列表与单个 app 查询
	status, body := env.do(t, "GET", "/v1/admin/apps", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "GET", "/v1/admin/apps", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list apps status=%d body=%s", status, body)
	}
	apps := decode[appListResp](t, body)
	if len(apps.Apps) != 2 || apps.Apps[0].ID != "life_app" || apps.Apps[1].ID != "other_life_app" || apps.Apps[0].Status != domain.AppStatusActive || apps.Apps[1].Status != domain.AppStatusActive {
		t.Fatalf("unexpected apps list: %+v", apps)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps/life_app", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("get app status=%d body=%s", status, body)
	}
	if got := decode[domain.App](t, body); got.ID != "life_app" || got.Name != "Lifecycle App" || got.Status != domain.AppStatusActive || got.CreatedAt.IsZero() {
		t.Fatalf("unexpected get app: %+v", got)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps/missing_app", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "GET", "/v1/admin/apps/missing_app/keys", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")

	issueKey := func(appID string) keyResp {
		t.Helper()
		status, body := env.do(t, "POST", "/v1/admin/apps/"+appID+"/keys", adminHeaders(), nil)
		if status != http.StatusCreated {
			t.Fatalf("issue key for %s status=%d body=%s", appID, status, body)
		}
		return decode[keyResp](t, body)
	}
	k1 := issueKey("life_app")
	k2 := issueKey("life_app")
	otherKey := issueKey("other_life_app")
	if k1.KeyID == k2.KeyID {
		t.Fatalf("two issued keys share key_id %q", k1.KeyID)
	}

	// 用不存在的 out_trade_no 探测认证：通过认证会是 404 order_not_found，否则 401。
	authCheck := func(token string, authorized bool) {
		t.Helper()
		status, body := env.do(t, "GET", "/v1/payment-orders?out_trade_no=lifecycle-probe", bearer(token), nil)
		if authorized {
			if status != http.StatusNotFound {
				t.Fatalf("key should authenticate, status=%d body=%s", status, body)
			}
			if envErr := decode[errorEnvelope](t, body); envErr.Error.Code != "order_not_found" {
				t.Fatalf("key should authenticate, code=%q body=%s", envErr.Error.Code, body)
			}
			return
		}
		expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	}
	authCheck(k1.APIKey, true)
	authCheck(k2.APIKey, true)
	authCheck(otherKey.APIKey, true)

	// key 列表：返回元数据、不泄漏 secret 明文/哈希。
	status, body = env.do(t, "GET", "/v1/admin/apps/life_app/keys", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "GET", "/v1/admin/apps/life_app/keys", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list keys status=%d body=%s", status, body)
	}
	for _, key := range []keyResp{k1, k2} {
		dot := strings.LastIndex(key.APIKey, ".")
		if dot < 0 {
			t.Fatalf("malformed api_key for %s", key.KeyID)
		}
		secret := key.APIKey[dot+1:]
		if strings.Contains(string(body), secret) {
			t.Fatalf("key list leaked secret for %s", key.KeyID)
		}
	}
	if strings.Contains(string(body), "secret_hash") || strings.Contains(string(body), "secret") {
		t.Fatalf("key list should not include hash fields: %s", body)
	}
	keysResp := decode[apiKeyListResp](t, body)
	if len(keysResp.Keys) != 2 {
		t.Fatalf("keys list len=%d, want 2", len(keysResp.Keys))
	}
	findKey := func(keys []domain.APIKey, keyID string) *domain.APIKey {
		t.Helper()
		for i := range keys {
			if keys[i].KeyID == keyID {
				return &keys[i]
			}
		}
		t.Fatalf("key %s not found in list: %+v", keyID, keys)
		return nil
	}
	listed1 := findKey(keysResp.Keys, k1.KeyID)
	listed2 := findKey(keysResp.Keys, k2.KeyID)
	if listed1.AppID != "life_app" || listed2.AppID != "life_app" || listed1.CreatedAt.IsZero() || listed2.CreatedAt.IsZero() || listed1.RevokedAt != nil || listed2.RevokedAt != nil || listed1.SecretHash != "" || listed2.SecretHash != "" {
		t.Fatalf("unexpected issued key metadata: %+v / %+v", listed1, listed2)
	}

	// 吊销 k1：幂等、保留首次 revoked_at；k1 认证失败，k2/其他 app key 不受影响。
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys/"+k1.KeyID+"/revoke", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("revoke k1 status=%d body=%s", status, body)
	}
	revoked := decode[domain.APIKey](t, body)
	if revoked.KeyID != k1.KeyID || revoked.AppID != "life_app" || revoked.RevokedAt == nil || revoked.SecretHash != "" {
		t.Fatalf("unexpected revoke response: %+v", revoked)
	}
	firstRevokedAt := *revoked.RevokedAt
	authCheck(k1.APIKey, false)
	authCheck(k2.APIKey, true)
	authCheck(otherKey.APIKey, true)
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys/"+k1.KeyID+"/revoke", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("repeat revoke status=%d body=%s", status, body)
	}
	if revoked2 := decode[domain.APIKey](t, body); revoked2.RevokedAt == nil || !revoked2.RevokedAt.Equal(firstRevokedAt) {
		t.Fatalf("repeat revoke changed revoked_at: %+v vs %v", revoked2.RevokedAt, firstRevokedAt)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps/life_app/keys", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list keys after revoke status=%d body=%s", status, body)
	}
	keysAfterRevoke := decode[apiKeyListResp](t, body)
	if len(keysAfterRevoke.Keys) != 2 {
		t.Fatalf("keys list after revoke len=%d, want 2", len(keysAfterRevoke.Keys))
	}
	if listed1 := findKey(keysAfterRevoke.Keys, k1.KeyID); listed1.RevokedAt == nil || !listed1.RevokedAt.Equal(firstRevokedAt) {
		t.Fatalf("revoked key metadata lost revoked_at: %+v", listed1)
	}
	if listed2 := findKey(keysAfterRevoke.Keys, k2.KeyID); listed2.RevokedAt != nil {
		t.Fatalf("unrevoked key unexpectedly revoked: %+v", listed2)
	}

	// 跨 app/未知 key/未知 app/无鉴权均不得越权吊销。
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys/"+otherKey.KeyID+"/revoke", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "key_not_found")
	authCheck(otherKey.APIKey, true)
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys/key_missing/revoke", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "key_not_found")
	status, body = env.do(t, "POST", "/v1/admin/apps/missing_app/keys/"+k1.KeyID+"/revoke", adminHeaders(), nil)
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys/"+k2.KeyID+"/revoke", nil, nil)
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	authCheck(k2.APIKey, true)

	// PATCH 禁用/启用 app：仅 admin；非法状态 400；不存在 404。
	status, body = env.do(t, "PATCH", "/v1/admin/apps/life_app", nil, map[string]any{"status": "disabled"})
	expectError(t, status, body, http.StatusUnauthorized, "unauthorized")
	status, body = env.do(t, "PATCH", "/v1/admin/apps/missing_app", adminHeaders(), map[string]any{"status": "disabled"})
	expectError(t, status, body, http.StatusNotFound, "app_not_found")
	status, body = env.do(t, "PATCH", "/v1/admin/apps/life_app", adminHeaders(), map[string]any{"status": "paused"})
	expectError(t, status, body, http.StatusBadRequest, "invalid_request")
	status, body = env.do(t, "PATCH", "/v1/admin/apps/life_app", adminHeaders(), map[string]any{"status": "disabled"})
	if status != http.StatusOK {
		t.Fatalf("disable app status=%d body=%s", status, body)
	}
	if got := decode[domain.App](t, body); got.ID != "life_app" || got.Status != domain.AppStatusDisabled {
		t.Fatalf("unexpected disabled app: %+v", got)
	}
	authCheck(k2.APIKey, false)
	authCheck(otherKey.APIKey, true)
	status, body = env.do(t, "POST", "/v1/admin/apps/life_app/keys", adminHeaders(), nil)
	expectError(t, status, body, http.StatusConflict, "app_disabled")
	status, body = env.do(t, "PUT", "/v1/admin/apps/life_app/webhook", adminHeaders(), map[string]any{"url": "https://example.com/hook"})
	expectError(t, status, body, http.StatusConflict, "app_disabled")
	status, body = env.do(t, "PATCH", "/v1/admin/apps/life_app", adminHeaders(), map[string]any{"status": "disabled"})
	if status != http.StatusOK || decode[domain.App](t, body).Status != domain.AppStatusDisabled {
		t.Fatalf("repeat disable app status=%d body=%s", status, body)
	}
	status, body = env.do(t, "GET", "/v1/admin/apps", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("list apps while disabled status=%d body=%s", status, body)
	}
	appsWhileDisabled := decode[appListResp](t, body)
	if len(appsWhileDisabled.Apps) != 2 || appsWhileDisabled.Apps[0].ID != "life_app" || appsWhileDisabled.Apps[0].Status != domain.AppStatusDisabled || appsWhileDisabled.Apps[1].ID != "other_life_app" || appsWhileDisabled.Apps[1].Status != domain.AppStatusActive {
		t.Fatalf("unexpected apps list while disabled: %+v", appsWhileDisabled)
	}

	// 重新启用：旧未吊销 key 恢复，已吊销 key 保持吊销，可签发新 key。
	status, body = env.do(t, "PATCH", "/v1/admin/apps/life_app", adminHeaders(), map[string]any{"status": "active"})
	if status != http.StatusOK {
		t.Fatalf("enable app status=%d body=%s", status, body)
	}
	if got := decode[domain.App](t, body); got.Status != domain.AppStatusActive {
		t.Fatalf("unexpected enabled app: %+v", got)
	}
	authCheck(k2.APIKey, true)
	authCheck(k1.APIKey, false)
	k3 := issueKey("life_app")
	authCheck(k3.APIKey, true)
	status, body = env.do(t, "GET", "/v1/admin/apps/life_app/keys", adminHeaders(), nil)
	if status != http.StatusOK {
		t.Fatalf("final keys list status=%d body=%s", status, body)
	}
	finalKeys := decode[apiKeyListResp](t, body)
	if len(finalKeys.Keys) != 3 {
		t.Fatalf("final keys list len=%d, want 3", len(finalKeys.Keys))
	}
	if findKey(finalKeys.Keys, k1.KeyID).RevokedAt == nil || findKey(finalKeys.Keys, k2.KeyID).RevokedAt != nil || findKey(finalKeys.Keys, k3.KeyID).RevokedAt != nil {
		t.Fatalf("final key revocation states unexpected: %+v", finalKeys.Keys)
	}
}
