package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

type partnerAPIResp struct {
	Success bool           `json:"success"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

func setupPartnerTestDB(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	common.RedisEnabled = false
	common.MemoryCacheEnabled = false
	common.IsMasterNode = true
	common.SQLitePath = filepath.Join(t.TempDir(), "partner-test.db")
	t.Setenv("SQL_DSN", "local")
	t.Setenv("LOG_SQL_DSN", "")
	if err := model.InitDB(); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	if err := model.InitLogDB(); err != nil {
		t.Fatalf("InitLogDB failed: %v", err)
	}
	t.Cleanup(func() {
		if model.DB != nil {
			if db, err := model.DB.DB(); err == nil {
				_ = db.Close()
			}
		}
	})
}

func setupPartnerEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PARTNER_API_ENABLED", "true")
	t.Setenv("PARTNER_API_TOKEN", "test-partner-token")
	t.Setenv("PARTNER_API_ALLOWED_IPS", "192.0.2.0/24,127.0.0.1")
	t.Setenv("PARTNER_API_DEFAULT_GROUP", "partner-default")
}

func newPartnerRouter() *gin.Engine {
	r := gin.New()
	p := r.Group("/api/partner")
	p.Use(middleware.PartnerAPIAuth())
	p.GET("/overview", PartnerOverview)
	p.GET("/models", PartnerGetModels)
	p.GET("/logs", PartnerGetLogs)
	p.GET("/logs/stat", PartnerGetLogsStat)
	p.POST("/users", PartnerCreateUser)
	p.GET("/users", PartnerListUsers)
	p.GET("/users/search", PartnerSearchUsers)
	p.GET("/users/:id", PartnerGetUser)
	p.POST("/users/:id/manage", PartnerManageUser)
	p.POST("/users/:id/tokens", PartnerCreateToken)
	p.GET("/users/:id/tokens", PartnerListTokens)
	p.GET("/users/:id/tokens/search", PartnerSearchTokens)
	p.GET("/users/:id/tokens/:token_id", PartnerGetToken)
	p.PUT("/users/:id/tokens/:token_id/status", PartnerUpdateTokenStatus)
	p.DELETE("/users/:id/tokens/:token_id", PartnerDeleteToken)
	p.POST("/users/:id/quota/topup", PartnerTopUp)
	return r
}

func partnerRequest(t *testing.T, r http.Handler, method string, path string, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Authorization", "Bearer test-partner-token")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decodePartnerResp(t *testing.T, w *httptest.ResponseRecorder) partnerAPIResp {
	t.Helper()
	resp := partnerAPIResp{}
	if err := common.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response failed: %v body=%s", err, w.Body.String())
	}
	return resp
}

func newTokenAuthTestRouter() *gin.Engine {
	r := gin.New()
	r.Use(middleware.TokenAuth())
	r.GET("/protected", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true, "user_id": c.GetInt("id"), "token_id": c.GetInt("token_id")})
	})
	return r
}

func tokenAuthRequest(t *testing.T, r http.Handler, key string, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.RemoteAddr = remoteAddr
	req.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestPartnerAPIAuthMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := newPartnerRouter()
	t.Setenv("PARTNER_API_TOKEN", "test-partner-token")
	t.Setenv("PARTNER_API_ALLOWED_IPS", "192.0.2.0/24")
	t.Setenv("PARTNER_API_DEFAULT_GROUP", "partner-default")

	t.Setenv("PARTNER_API_ENABLED", "false")
	w := partnerRequest(t, r, http.MethodGet, "/api/partner/overview", "")
	if decodePartnerResp(t, w).Success {
		t.Fatalf("disabled partner api should reject")
	}

	t.Setenv("PARTNER_API_ENABLED", "true")
	req := httptest.NewRequest(http.MethodGet, "/api/partner/overview", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if decodePartnerResp(t, w).Success {
		t.Fatalf("missing authorization should reject")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/partner/overview", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Authorization", "Bearer wrong")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if decodePartnerResp(t, w).Success {
		t.Fatalf("wrong token should reject")
	}

	req = httptest.NewRequest(http.MethodGet, "/api/partner/overview", nil)
	req.RemoteAddr = "198.51.100.10:12345"
	req.Header.Set("Authorization", "Bearer test-partner-token")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if decodePartnerResp(t, w).Success {
		t.Fatalf("disallowed ip should reject")
	}
}

func TestPartnerUserTokenTopUpLifecycle(t *testing.T) {
	setupPartnerTestDB(t)
	setupPartnerEnv(t)
	r := newPartnerRouter()

	w := partnerRequest(t, r, http.MethodPost, "/api/partner/users", `{"username":"alice","password":"secret-pass","display_name":"Alice","initial_quota":100,"role":100}`)
	resp := decodePartnerResp(t, w)
	if resp.Success {
		t.Fatalf("admin/root role should be rejected")
	}

	w = partnerRequest(t, r, http.MethodPost, "/api/partner/users", `{"username":"alice","display_name":"Alice","initial_quota":100}`)
	if decodePartnerResp(t, w).Success {
		t.Fatalf("missing password should fail")
	}

	w = partnerRequest(t, r, http.MethodPost, "/api/partner/users", `{"username":"alice","password":"secret-pass","display_name":"Alice","initial_quota":100}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success {
		t.Fatalf("create user failed: %s", resp.Message)
	}
	if resp.Data["group"] != "partner-default" {
		t.Fatalf("user group = %v", resp.Data["group"])
	}
	if _, ok := resp.Data["password"]; ok {
		t.Fatalf("create user response must not return password")
	}
	userID := int(resp.Data["id"].(float64))
	userPath := "/api/partner/users/" + strconv.Itoa(userID)

	w = partnerRequest(t, r, http.MethodPost, "/api/partner/users", `{"username":"alice"}`)
	if decodePartnerResp(t, w).Success {
		t.Fatalf("duplicate username should fail")
	}

	w = partnerRequest(t, r, http.MethodPost, userPath+"/tokens", `{"name":"crm"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || resp.Data["key"] == "" {
		t.Fatalf("create token should return plaintext key once: %+v", resp)
	}

	w = partnerRequest(t, r, http.MethodGet, userPath+"/tokens?p=1&page_size=10", "")
	resp = decodePartnerResp(t, w)
	items, _ := resp.Data["items"].([]any)
	if !resp.Success || len(items) != 1 {
		t.Fatalf("token list failed: %+v", resp)
	}
	item := items[0].(map[string]any)
	masked := item["key"].(string)
	if masked == "" || !strings.Contains(masked, "*") || masked == resp.Data["key"] {
		t.Fatalf("token list should return masked key, got %q", masked)
	}
	tokenID := int(item["id"].(float64))

	w = partnerRequest(t, r, http.MethodPost, userPath+"/quota/topup", `{"amount":50,"external_request_id":"order-1","remark":"first"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success {
		t.Fatalf("topup failed: %s", resp.Message)
	}
	quota, _ := model.GetUserQuota(userID, true)
	if quota != 150 {
		t.Fatalf("quota after topup = %d", quota)
	}

	w = partnerRequest(t, r, http.MethodPost, userPath+"/quota/topup", `{"amount":50,"external_request_id":"order-1","remark":"first"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || resp.Data["idempotent_replay"] != true {
		t.Fatalf("identical topup should replay: %+v", resp)
	}
	quota, _ = model.GetUserQuota(userID, true)
	if quota != 150 {
		t.Fatalf("quota should not increase twice, got %d", quota)
	}

	w = partnerRequest(t, r, http.MethodPost, userPath+"/quota/topup", `{"amount":60,"external_request_id":"order-1","remark":"first"}`)
	if w.Code != http.StatusConflict || decodePartnerResp(t, w).Success {
		t.Fatalf("conflicting topup should return conflict")
	}

	w = partnerRequest(t, r, http.MethodPost, userPath+"/manage", `{"action":"disable"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["status"].(float64)) != common.UserStatusDisabled {
		t.Fatalf("disable user failed: %+v", resp)
	}
	w = partnerRequest(t, r, http.MethodPost, userPath+"/manage", `{"action":"enable"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["status"].(float64)) != common.UserStatusEnabled {
		t.Fatalf("enable user failed: %+v", resp)
	}

	w = partnerRequest(t, r, http.MethodPut, userPath+"/tokens/"+strconv.Itoa(tokenID)+"/status", `{"action":"disable"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["status"].(float64)) != common.TokenStatusDisabled {
		t.Fatalf("disable token failed: %+v", resp)
	}
	w = partnerRequest(t, r, http.MethodPut, userPath+"/tokens/"+strconv.Itoa(tokenID)+"/status", `{"action":"enable"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["status"].(float64)) != common.TokenStatusEnabled {
		t.Fatalf("enable token failed: %+v", resp)
	}
	w = partnerRequest(t, r, http.MethodDelete, userPath+"/tokens/"+strconv.Itoa(tokenID), "")
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("delete token failed")
	}
	if _, err := model.GetTokenByIds(tokenID, userID); err == nil {
		t.Fatalf("deleted token should be soft-deleted and hidden from normal query")
	}
}

func TestPartnerTokenSecurityAndAuthRules(t *testing.T) {
	setupPartnerTestDB(t)
	setupPartnerEnv(t)
	_ = ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"partner-default":1}`)
	model.InvalidatePricingCache()
	partnerRouter := newPartnerRouter()

	w := partnerRequest(t, partnerRouter, http.MethodPost, "/api/partner/users", `{"username":"secure-a","password":"secret-pass","display_name":"Secure A","initial_quota":1000}`)
	resp := decodePartnerResp(t, w)
	if w.Code != http.StatusOK || !resp.Success {
		t.Fatalf("create user failed: code=%d resp=%+v", w.Code, resp)
	}
	userID := int(resp.Data["id"].(float64))
	userPath := "/api/partner/users/" + strconv.Itoa(userID)

	w = partnerRequest(t, partnerRouter, http.MethodPost, userPath+"/tokens", `{"name":"secure-key","remark":"security test"}`)
	resp = decodePartnerResp(t, w)
	if w.Code != http.StatusOK || !resp.Success {
		t.Fatalf("create token failed: code=%d resp=%+v", w.Code, resp)
	}
	plainKey, ok := resp.Data["key"].(string)
	if !ok || plainKey == "" || strings.Contains(plainKey, "sha256:") {
		t.Fatalf("create token should return plaintext key once, got %+v", resp.Data["key"])
	}

	var stored model.Token
	if err := model.DB.Where("user_id = ? AND name = ?", userID, "secure-key").First(&stored).Error; err != nil {
		t.Fatalf("load stored token: %v", err)
	}
	if stored.Key == plainKey || strings.Contains(stored.Key, plainKey) || !model.IsTokenKeyHashed(stored.Key) {
		t.Fatalf("stored token key must be hashed, stored=%q plain=%q", stored.Key, plainKey)
	}
	if token, err := model.ValidateUserToken(plainKey); err != nil || token.Id != stored.Id {
		t.Fatalf("hashed partner token should validate by plaintext key: token=%+v err=%v", token, err)
	}

	w = partnerRequest(t, partnerRouter, http.MethodGet, userPath+"/tokens?p=1&page_size=10", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success {
		t.Fatalf("list tokens failed: %+v", resp)
	}
	if strings.Contains(w.Body.String(), plainKey) {
		t.Fatalf("token list leaked plaintext key: %s", w.Body.String())
	}
	w = partnerRequest(t, partnerRouter, http.MethodGet, userPath+"/tokens/"+strconv.Itoa(stored.Id), "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || strings.Contains(w.Body.String(), plainKey) {
		t.Fatalf("token detail should be masked and not leak plaintext: code=%d body=%s", w.Code, w.Body.String())
	}
	w = partnerRequest(t, partnerRouter, http.MethodGet, userPath+"/tokens/search?token="+plainKey+"&p=1&page_size=10", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["total"].(float64)) != 1 || strings.Contains(w.Body.String(), plainKey) {
		t.Fatalf("exact token search should find hashed token and not leak plaintext: code=%d body=%s", w.Code, w.Body.String())
	}

	w = partnerRequest(t, partnerRouter, http.MethodPost, "/api/partner/users", `{"username":"secure-b","password":"secret-pass","display_name":"Secure B"}`)
	resp = decodePartnerResp(t, w)
	if !resp.Success {
		t.Fatalf("create second user failed: %+v", resp)
	}
	otherUserID := int(resp.Data["id"].(float64))
	w = partnerRequest(t, partnerRouter, http.MethodGet, "/api/partner/users/"+strconv.Itoa(otherUserID)+"/tokens/"+strconv.Itoa(stored.Id), "")
	if decodePartnerResp(t, w).Success {
		t.Fatalf("partner token detail must enforce user ownership")
	}

	authRouter := newTokenAuthTestRouter()
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatalf("enabled token should pass TokenAuth: code=%d body=%s", w.Code, w.Body.String())
	}

	allowIps := "198.51.100.0/24"
	if err := model.DB.Model(&model.Token{}).Where("id = ?", stored.Id).Update("allow_ips", allowIps).Error; err != nil {
		t.Fatalf("set allow ips: %v", err)
	}
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), plainKey) {
		t.Fatalf("non-allowlisted ip should be rejected without leaking key: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := model.DB.Model(&model.Token{}).Where("id = ?", stored.Id).Update("allow_ips", "").Error; err != nil {
		t.Fatalf("clear allow ips: %v", err)
	}

	w = partnerRequest(t, partnerRouter, http.MethodPut, userPath+"/tokens/"+strconv.Itoa(stored.Id)+"/status", `{"action":"disable","remark":"disable token"}`)
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("disable token failed: %s", w.Body.String())
	}
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), plainKey) {
		t.Fatalf("disabled token should be rejected without leaking key: code=%d body=%s", w.Code, w.Body.String())
	}
	w = partnerRequest(t, partnerRouter, http.MethodPut, userPath+"/tokens/"+strconv.Itoa(stored.Id)+"/status", `{"action":"enable","remark":"enable token"}`)
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("enable token failed: %s", w.Body.String())
	}

	if err := model.DB.Model(&model.Token{}).Where("id = ?", stored.Id).Updates(map[string]any{"expired_time": common.GetTimestamp() - 1, "status": common.TokenStatusEnabled}).Error; err != nil {
		t.Fatalf("expire token: %v", err)
	}
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expired token should be rejected: code=%d body=%s", w.Code, w.Body.String())
	}
	if err := model.DB.Model(&model.Token{}).Where("id = ?", stored.Id).Updates(map[string]any{"expired_time": int64(-1), "status": common.TokenStatusEnabled}).Error; err != nil {
		t.Fatalf("restore token: %v", err)
	}

	w = partnerRequest(t, partnerRouter, http.MethodPost, userPath+"/manage", `{"action":"disable","remark":"disable user"}`)
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("disable user failed: %s", w.Body.String())
	}
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusForbidden {
		t.Fatalf("disabled user should block token call: code=%d body=%s", w.Code, w.Body.String())
	}
	w = partnerRequest(t, partnerRouter, http.MethodPost, userPath+"/manage", `{"action":"enable","remark":"enable user"}`)
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("enable user failed: %s", w.Body.String())
	}

	w = partnerRequest(t, partnerRouter, http.MethodDelete, userPath+"/tokens/"+strconv.Itoa(stored.Id)+"?remark=delete%20token", "")
	if !decodePartnerResp(t, w).Success {
		t.Fatalf("delete token failed: %s", w.Body.String())
	}
	w = tokenAuthRequest(t, authRouter, plainKey, "192.0.2.10:12345")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("deleted token should be rejected: code=%d body=%s", w.Code, w.Body.String())
	}

	var logs []model.Log
	if err := model.LOG_DB.Where("type = ? AND user_id = ?", model.LogTypeManage, userID).Find(&logs).Error; err != nil {
		t.Fatalf("load audit logs: %v", err)
	}
	joined := ""
	for _, log := range logs {
		joined += log.Content + "\n" + log.Other + "\n"
	}
	for _, action := range []string{"create_token", "disable_token", "enable_token", "disable_user", "enable_user", "delete_token"} {
		if !strings.Contains(joined, action) {
			t.Fatalf("audit logs missing %s: %s", action, joined)
		}
	}
	for _, forbidden := range []string{plainKey, "test-partner-token", "secret-pass"} {
		if forbidden != "" && strings.Contains(joined, forbidden) {
			t.Fatalf("audit logs leaked sensitive value %q: %s", forbidden, joined)
		}
	}
}

func TestPartnerAPIEndToEndOpenAIChatCompletion(t *testing.T) {
	setupPartnerTestDB(t)
	setupPartnerEnv(t)
	_ = ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"partner-default":1}`)
	_ = ratio_setting.UpdateModelRatioByJSONString(`{"partner-e2e-model":1}`)
	model.InvalidatePricingCache()
	service.InitHttpClient()

	fakeUpstreamCalls := 0
	fakeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fakeUpstreamCalls++
		if req.URL.Path != "/v1/chat/completions" {
			t.Fatalf("unexpected upstream path: %s", req.URL.Path)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer fake-provider-key" {
			t.Fatalf("provider authorization header mismatch: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl_partner_e2e","object":"chat.completion","created":1710000000,"model":"partner-e2e-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`))
	}))
	defer fakeUpstream.Close()

	channel := &model.Channel{Id: 2001, Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Name: "partner-e2e-openai", Key: "fake-provider-key", Models: "partner-e2e-model", Group: "partner-default", BaseURL: &fakeUpstream.URL}
	if err := model.DB.Create(channel).Error; err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if err := model.DB.Create(&model.Ability{Group: "partner-default", Model: "partner-e2e-model", ChannelId: channel.Id, Enabled: true, Weight: 100}).Error; err != nil {
		t.Fatalf("seed ability: %v", err)
	}

	r := gin.New()
	api := r.Group("/api/partner")
	api.Use(middleware.PartnerAPIAuth())
	api.GET("/overview", PartnerOverview)
	api.GET("/logs", PartnerGetLogs)
	api.GET("/logs/stat", PartnerGetLogsStat)
	api.POST("/users", PartnerCreateUser)
	api.POST("/users/:id/tokens", PartnerCreateToken)
	api.POST("/users/:id/quota/topup", PartnerTopUp)
	r.Use(middleware.CORS())
	r.Use(middleware.DecompressRequestMiddleware())
	r.Use(middleware.BodyStorageCleanup())
	r.Use(middleware.StatsMiddleware())
	relayV1 := r.Group("/v1")
	relayV1.Use(middleware.RouteTag("relay"))
	relayV1.Use(middleware.SystemPerformanceCheck())
	relayV1.Use(middleware.TokenAuth())
	relayV1.Use(middleware.ModelRequestRateLimit())
	relayV1.Use(middleware.Distribute())
	relayV1.POST("/chat/completions", func(c *gin.Context) {
		Relay(c, "openai")
	})

	w := partnerRequest(t, r, http.MethodPost, "/api/partner/users", `{"username":"e2e-user","password":"secret-pass","display_name":"E2E User","initial_quota":0}`)
	resp := decodePartnerResp(t, w)
	if w.Code != http.StatusOK || !resp.Success {
		t.Fatalf("create user failed: code=%d body=%s", w.Code, w.Body.String())
	}
	userID := int(resp.Data["id"].(float64))
	userPath := "/api/partner/users/" + strconv.Itoa(userID)

	w = partnerRequest(t, r, http.MethodPost, userPath+"/tokens", `{"name":"e2e-key"}`)
	resp = decodePartnerResp(t, w)
	if w.Code != http.StatusOK || !resp.Success {
		t.Fatalf("create key failed: code=%d body=%s", w.Code, w.Body.String())
	}
	plainKey := resp.Data["key"].(string)
	if plainKey == "" {
		t.Fatalf("create key returned empty key")
	}

	w = partnerRequest(t, r, http.MethodPost, userPath+"/quota/topup", `{"amount":1000,"external_request_id":"e2e-order-1","remark":"e2e topup"}`)
	resp = decodePartnerResp(t, w)
	if w.Code != http.StatusOK || !resp.Success {
		t.Fatalf("topup failed: code=%d body=%s", w.Code, w.Body.String())
	}
	quotaBefore, _ := model.GetUserQuota(userID, true)
	if quotaBefore != 1000 {
		t.Fatalf("quota after topup = %d", quotaBefore)
	}

	llmBody := `{"model":"partner-e2e-model","messages":[{"role":"user","content":"hello"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(llmBody))
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Authorization", "Bearer "+plainKey)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("chat completion failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if fakeUpstreamCalls != 1 {
		t.Fatalf("fake upstream calls = %d", fakeUpstreamCalls)
	}
	var llmResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &llmResp); err != nil {
		t.Fatalf("decode llm response: %v body=%s", err, w.Body.String())
	}
	if llmResp["id"] != "chatcmpl_partner_e2e" || strings.Contains(w.Body.String(), plainKey) || strings.Contains(w.Body.String(), "fake-provider-key") {
		t.Fatalf("llm response invalid or leaked sensitive values: %s", w.Body.String())
	}

	quotaAfter, _ := model.GetUserQuota(userID, true)
	if quotaAfter >= quotaBefore {
		t.Fatalf("quota was not deducted: before=%d after=%d", quotaBefore, quotaAfter)
	}

	var consumeLog model.Log
	if err := model.LOG_DB.Where("user_id = ? AND type = ? AND model_name = ?", userID, model.LogTypeConsume, "partner-e2e-model").First(&consumeLog).Error; err != nil {
		t.Fatalf("consume log not found: %v", err)
	}
	if consumeLog.Quota <= 0 || consumeLog.PromptTokens != 10 || consumeLog.CompletionTokens != 5 || consumeLog.Group != "partner-default" || consumeLog.TokenName != "e2e-key" {
		t.Fatalf("consume log fields invalid: %+v", consumeLog)
	}
	if strings.Contains(consumeLog.Other, plainKey) || strings.Contains(consumeLog.Other, "fake-provider-key") {
		t.Fatalf("consume log leaked sensitive values: %+v", consumeLog)
	}

	w = partnerRequest(t, r, http.MethodGet, "/api/partner/logs?type=2&username=e2e-user&model_name=partner-e2e-model&p=1&page_size=10", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["total"].(float64)) != 1 {
		t.Fatalf("partner logs did not return consume log: code=%d body=%s", w.Code, w.Body.String())
	}
	w = partnerRequest(t, r, http.MethodGet, "/api/partner/logs/stat?type=2&username=e2e-user&model_name=partner-e2e-model", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["quota"].(float64)) != consumeLog.Quota {
		t.Fatalf("partner log stat invalid: %+v logQuota=%d", resp, consumeLog.Quota)
	}
	w = partnerRequest(t, r, http.MethodGet, "/api/partner/overview", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["today_requests"].(float64)) != 1 || int(resp.Data["today_quota"].(float64)) != consumeLog.Quota || int(resp.Data["today_prompt_tokens"].(float64)) != 10 || int(resp.Data["today_completion_tokens"].(float64)) != 5 {
		t.Fatalf("overview did not include relay usage: %+v logQuota=%d", resp, consumeLog.Quota)
	}
}

func TestPartnerLogsModelsAndOverview(t *testing.T) {
	setupPartnerTestDB(t)
	setupPartnerEnv(t)
	r := newPartnerRouter()

	user := &model.User{Username: "bob", Password: "hashed", DisplayName: "Bob", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "partner-default", Quota: 200, UsedQuota: 30, AffCode: "bobb"}
	if err := model.DB.Create(user).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	token := &model.Token{UserId: user.Id, Name: "tok", Key: "test-key", Status: common.TokenStatusEnabled, CreatedTime: common.GetTimestamp(), AccessedTime: common.GetTimestamp(), ExpiredTime: -1, UnlimitedQuota: true, Group: "partner-default"}
	if err := model.DB.Create(token).Error; err != nil {
		t.Fatalf("seed token: %v", err)
	}
	now := time.Now().Unix()
	if err := model.LOG_DB.Create(&model.Log{UserId: user.Id, Username: user.Username, TokenName: token.Name, CreatedAt: now, Type: model.LogTypeConsume, ModelName: "partner-model", Quota: 12, PromptTokens: 3, CompletionTokens: 4, Group: "partner-default", RequestId: "rid", UpstreamRequestId: "urid"}).Error; err != nil {
		t.Fatalf("seed consume log: %v", err)
	}
	if err := model.LOG_DB.Create(&model.Log{UserId: user.Id, Username: user.Username, CreatedAt: now, Type: model.LogTypeError, ModelName: "partner-model", Group: "partner-default"}).Error; err != nil {
		t.Fatalf("seed error log: %v", err)
	}

	w := partnerRequest(t, r, http.MethodGet, "/api/partner/logs?type=2&start_timestamp=1&end_timestamp=9999999999&username=bob&token_name=tok&model_name=partner-model&channel=0&group=ignored&request_id=rid&upstream_request_id=urid&p=1&page_size=10", "")
	resp := decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["total"].(float64)) != 1 {
		t.Fatalf("logs query should follow admin params and force group: %+v", resp)
	}
	w = partnerRequest(t, r, http.MethodGet, "/api/partner/logs/stat?username=bob&model_name=partner-model", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["quota"].(float64)) != 12 {
		t.Fatalf("log stat failed: %+v", resp)
	}

	_ = ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"partner-default":2}`)
	_ = ratio_setting.UpdateModelRatioByJSONString(`{"partner-model":3}`)
	model.InvalidatePricingCache()
	if err := model.DB.Create(&model.Channel{Id: 100, Type: 1, Status: common.ChannelStatusEnabled, Name: "ch", Models: "partner-model", Group: "partner-default"}).Error; err != nil {
		t.Fatalf("seed channel: %v", err)
	}
	if err := model.DB.Create(&model.Ability{Group: "partner-default", Model: "partner-model", ChannelId: 100, Enabled: true}).Error; err != nil {
		t.Fatalf("seed ability: %v", err)
	}
	w = partnerRequest(t, r, http.MethodGet, "/api/partner/models", "")
	resp = decodePartnerResp(t, w)
	items, _ := resp.Data["items"].([]any)
	if !resp.Success || len(items) == 0 {
		t.Fatalf("models failed: %+v", resp)
	}
	modelItem := items[0].(map[string]any)
	if modelItem["availability_scope"] != "configured" || modelItem["group"] != "partner-default" || modelItem["model_ratio"].(float64) != 6 {
		t.Fatalf("model price ratio should apply group multiplier: %+v", modelItem)
	}

	w = partnerRequest(t, r, http.MethodGet, "/api/partner/overview", "")
	resp = decodePartnerResp(t, w)
	if !resp.Success || int(resp.Data["users_total"].(float64)) != 1 || int(resp.Data["tokens_enabled"].(float64)) != 1 || int(resp.Data["today_requests"].(float64)) != 1 || int(resp.Data["today_errors"].(float64)) != 1 {
		t.Fatalf("overview failed: %+v", resp)
	}
}
