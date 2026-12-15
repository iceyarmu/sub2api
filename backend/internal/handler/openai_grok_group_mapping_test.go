//go:build unit

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var mixedGrokAccountID atomic.Int64

// Exercise the actual handler, scheduler and protocol adapter with captured
// HTTP requests. Deliberately give both accounts a conflicting alias.
func TestOpenAIGrokPoolForward(t *testing.T) {
	const requested = "gpt-6.3-astra"
	const target = "grok-4.7"
	const ordinary = "gpt-5.4"
	for _, tc := range []struct {
		name                                        string
		openAIFirst, disabled, retry, stream, oauth bool
		path                                        string
	}{
		{name: "Grok wins"},
		{name: "Grok OAuth", oauth: true},
		{name: "OpenAI wins", openAIFirst: true},
		{name: "disabled", disabled: true},
		{name: "Grok to OpenAI", retry: true},
		{name: "OpenAI to Grok", openAIFirst: true, retry: true},
		{name: "stream", stream: true},
		{name: "chat", path: "/v1/chat/completions"},
		{name: "compact", path: "/v1/responses/compact"},
		{name: "messages", path: "/v1/messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := solToolsTestAccounts(true, true)
			// Failover may temporarily block the failed Grok account process-wide.
			accounts[0].ID = 776800 + mixedGrokAccountID.Add(2)
			accounts[1].ID = accounts[0].ID + 1
			accounts[0].Platform = service.PlatformGrok
			if tc.oauth {
				accounts[0].Type = service.AccountTypeOAuth
				accounts[0].Credentials = map[string]any{
					"access_token": "healthy-access", "refresh_token": "healthy-refresh",
					"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				}
			}
			accounts[0].Credentials["model_mapping"] = map[string]any{target: "grok-4.6"}
			accounts[1].Credentials["model_mapping"] = map[string]any{ordinary: "gpt-5.5"}
			if tc.openAIFirst {
				accounts[0].Priority = 10
			}

			wantIDs, wantModels := []int64{accounts[0].ID, accounts[1].ID}, []string{target, ordinary}
			if tc.openAIFirst || tc.disabled {
				wantIDs, wantModels = []int64{accounts[1].ID, accounts[0].ID}, []string{ordinary, target}
			}
			var responses []*http.Response
			if tc.retry {
				responses = append(responses, &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"overloaded"}}`))})
			} else {
				wantIDs, wantModels = wantIDs[:1], wantModels[:1]
			}
			contentType := "application/json"
			reply := strings.ReplaceAll(solToolsTestResponse, "gpt-6.1-sol", wantModels[len(wantModels)-1])
			if tc.stream || tc.path == "/v1/messages" {
				contentType = "text/event-stream"
				reply = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + reply + "}\n\n"
			}
			if tc.path == "/v1/chat/completions" {
				reply = `{"id":"chat_1","model":"grok-4.7","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
			}
			if tc.path == "/v1/responses/compact" {
				reply = `{"id":"resp_compact","object":"response","model":"grok-4.7","status":"completed","output":[{"type":"reasoning","encrypted_content":"test-state"}],"usage":{"input_tokens":1,"output_tokens":1}}`
			}
			responses = append(responses, &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(reply))})
			upstream := newAstraProCapturedUpstream(responses...)
			h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
			if tc.oauth {
				cache := &grokCredentialHandlerTokenCache{}
				provider := service.NewGrokTokenProvider(repo, cache)
				provider.SetRefreshAPI(service.NewOAuthRefreshAPI(repo, cache), &grokCredentialHandlerRefresher{})
				h.gatewayService = service.NewOpenAIGatewayService(
					repo, nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil, nil,
					nil, nil, nil, upstream, nil, nil, provider, nil, nil, nil, nil, nil)
			}
			body := fmt.Sprintf(`{"model":%q,"input":"hello","stream":%t}`, requested, tc.stream)
			if tc.path == "/v1/responses/compact" {
				body = fmt.Sprintf(`{"model":%q,"input":[{"type":"message","role":"user","content":"hi"}]}`, requested)
			} else if tc.path != "" {
				body = fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"max_tokens":128}`, requested)
			}
			c, rec := newAstraProFailoverContext(t, body)
			key, ok := middleware.GetAPIKeyFromContext(c)
			require.True(t, ok)
			key.Group.AllowMessagesDispatch = true
			key.Group.ModelMapping = map[string]string{requested: ordinary}
			if !tc.disabled {
				key.Group.ModelMapping["gpt-*-astra"] = target
			}
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.Group, key.Group))
			if tc.path != "" {
				c.Request.URL.Path = tc.path
			}
			switch tc.path {
			case "/v1/chat/completions":
				h.ChatCompletions(c)
			case "/v1/messages":
				h.Messages(c)
			default:
				h.Responses(c)
			}
			_, ids, bodies := upstream.snapshot()
			require.Equal(t, wantIDs, ids, rec.Body.String())
			for i, body := range bodies {
				require.Equal(t, wantModels[i], gjson.GetBytes(body, "model").String())
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			if tc.path == "/v1/responses/compact" {
				require.Equal(t, "compaction", gjson.GetBytes(rec.Body.Bytes(), "output.0.type").String())
			}
			require.Equal(t, service.PlatformOpenAI, key.Group.Platform)
			_, pinned := service.ResolvedTargetPlatformFromContext(c.Request.Context())
			require.False(t, pinned)
		})
	}
}

func TestOpenAIGrokPoolWebSocket(t *testing.T) {
	tc := openAIResponsesWSUsageLogCase{
		firstPayload:  `{"type":"response.create","model":"gpt-6.3-astra","input":"hi"}`,
		secondPayload: `{"type":"response.create","model":"gpt-6.1-sol","input":"again"}`,
		group: &service.Group{ID: 4201, Platform: service.PlatformOpenAI, Status: service.StatusActive,
			ModelMapping: map[string]string{"gpt-*-astra": "grok-4.7", "gpt-*-sol": "grok-4.6"}},
		accountPlatform:     service.PlatformGrok,
		accountModelMapping: map[string]any{"grok-4.7": "grok-4.3", "grok-4.6": "grok-4.3"},
		ingressMode:         service.OpenAIWSIngressModeCtxPool,
	}
	got := runOpenAIResponsesWebSocketUsageLogCase(t, tc)
	require.Len(t, got.upstreamPayloads, 2)
	for i, target := range []string{"grok-4.7", "grok-4.6"} {
		require.Equal(t, target, gjson.GetBytes(got.upstreamPayloads[i], "model").String())
		require.Equal(t, target, *got.logs[i].UpstreamModel)
		require.Equal(t, []string{"gpt-6.3-astra", "gpt-6.1-sol"}[i], got.logs[i].RequestedModel)
	}
	tc.secondTurnCloseExpected = true
	tc.closeReason = "model switch requires reconnect"
	// Both targets exist on the account, but only the first is priced.
	tc.channelPricing = []service.ChannelModelPricing{{Platform: service.PlatformOpenAI, Models: []string{"grok-4.7"}}}
	tc.billingModelSource = service.BillingModelSourceChannelMapped
	runOpenAIResponsesWebSocketUsageLogCase(t, tc)
	tc.channelPricing = nil
	tc.secondPayload = `{"type":"response.create","model":"gpt-6-luna","input":"no mapping"}`
	runOpenAIResponsesWebSocketUsageLogCase(t, tc)
}

func TestOpenAIGrokPoolTokenCounts(t *testing.T) {
	for path, body := range map[string]string{
		"/v1/messages/count_tokens":  `{"model":"gpt-6-sol","messages":[{"role":"user","content":"Hello"}]}`,
		"/v1/responses/input_tokens": `{"model":"gpt-6-sol","input":"Hello"}`,
	} {
		t.Run(path, func(t *testing.T) {
			accounts := solToolsTestAccounts(true)
			accounts[0].Platform = service.PlatformGrok
			delete(accounts[0].Credentials, "model_mapping")
			upstream := newAstraProCapturedUpstream()
			h, _ := newSolToolsFailoverHandler(t, accounts, upstream)
			c, rec := newAstraProFailoverContext(t, body)
			c.Request.URL.Path = path
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.Group.AllowMessagesDispatch = true
			key.Group.ModelMapping = map[string]string{"gpt-*-sol": "grok-4.7"}
			if path == "/v1/responses/input_tokens" {
				h.ResponsesInputTokens(c)
			} else {
				h.CountTokens(c)
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Positive(t, gjson.GetBytes(rec.Body.Bytes(), "input_tokens").Int())
			_, ids, _ := upstream.snapshot()
			require.Empty(t, ids, "Grok should use the local estimator")
		})
	}
}

func TestOpenAIGrokPoolPreviousResponse(t *testing.T) {
	accounts := solToolsTestAccounts(true, true)
	accounts[0].Platform = service.PlatformGrok
	for i := range accounts {
		delete(accounts[i].Credentials, "model_mapping")
	}
	answer := func() *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":"resp_grok_pool","object":"response","status":"completed","model":"grok-4.7","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
		}
	}
	upstream := newAstraProCapturedUpstream(answer(), answer())
	h, repo := newSolToolsFailoverHandler(t, accounts, upstream)
	for _, body := range []string{
		`{"model":"gpt-6-sol","input":"first"}`,
		`{"model":"gpt-6-sol","previous_response_id":"resp_grok_pool","input":"second"}`,
	} {
		c, rec := newAstraProFailoverContext(t, body)
		key, _ := middleware.GetAPIKeyFromContext(c)
		key.Group.ModelMapping = map[string]string{"gpt-*-sol": "grok-4.7"}
		h.Responses(c)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		repo.mu.Lock()
		repo.accounts[0].Priority = 20
		repo.mu.Unlock()
	}
	_, ids, _ := upstream.snapshot()
	require.Equal(t, []int64{1, 1}, ids)
}

func TestOpenAIGrokPoolQuotaDenial(t *testing.T) {
	zero, now := 0.0, time.Now()
	billing := newPoolAttemptBilling(t, &service.UserPlatformQuotaCacheEntry{
		DailyLimitUSD: &zero, DailyWindowStart: &now, SchemaVersion: service.UserPlatformQuotaCacheSchemaV1,
	})
	t.Cleanup(billing.Stop)
	group := &service.Group{ID: 7, Platform: service.PlatformOpenAI, ModelMapping: map[string]string{"gpt-*-luna": "grok-4.7"}}
	key := &service.APIKey{Group: group, GroupID: &group.ID, User: &service.User{ID: 8}}
	const model = "gpt-6-luna"
	base := service.WithOpenAIGrokPool(context.Background(), key, model)
	require.Empty(t, service.QuotaPlatform(base, key))
	denials := newCompositePoolPlatformDenials()
	for _, platform := range []string{service.PlatformGrok, service.PlatformOpenAI} {
		attempt := evaluateCompositePoolAttemptPolicy(base, billing, &service.OpenAIGatewayService{}, key, nil, &service.Account{Platform: platform}, model, false)
		require.Equal(t, platform, service.QuotaPlatform(attempt.AttemptCtx, key))
		require.ErrorIs(t, attempt.Failure.QuotaErr, service.ErrUserPlatformDailyQuotaExhausted)
		denials.deny(platform)
		_, ok := compositePoolSelectionRetryContext(base, denials)
		require.Equal(t, platform == service.PlatformGrok, ok)
	}
}
