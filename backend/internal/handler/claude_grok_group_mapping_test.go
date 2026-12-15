//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaudeGrokPool(t *testing.T) {
	const requested, native, target = "claude-sonnet-4-6", "claude-sonnet-4-5", "grok-4.7"
	for _, tc := range []struct {
		name, path                                                       string
		nativeFirst, disabled, failover, unsupported, onlyGrok, fallback bool
	}{
		{name: "Grok"},
		{name: "only Grok without a native mapping", onlyGrok: true},
		{name: "Claude", nativeFirst: true},
		{name: "fallback with Grok", fallback: true, onlyGrok: true},
		{name: "fallback without Grok", fallback: true, disabled: true},
		{name: "fallback count", fallback: true, onlyGrok: true, path: "/v1/messages/count_tokens"},
		{name: "fallback native count", fallback: true, nativeFirst: true, path: "/v1/messages/count_tokens"},
		{name: "fallback chat", fallback: true, onlyGrok: true, path: "/v1/chat/completions"},
		{name: "fallback responses", fallback: true, onlyGrok: true, path: "/v1/responses"},
		{name: "no rule", disabled: true},
		{name: "Grok whitelist", unsupported: true},
		{name: "Claude to Grok", nativeFirst: true, failover: true},
		{name: "Grok to Claude", failover: true},
		{name: "count", path: "/v1/messages/count_tokens"},
		{name: "chat", path: "/v1/chat/completions"},
		{name: "responses", path: "/v1/responses"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grok := poolAnthropicAccount(887000+mixedGrokAccountID.Add(2), 41011, 0)
			grok.Platform = service.PlatformGrok
			grok.Credentials["model_mapping"] = map[string]any{target: "grok-4.3"}
			if tc.unsupported {
				grok.Credentials["model_mapping"] = map[string]any{"grok-4.6": "grok-4.6"}
			}
			claude := poolAnthropicAccount(887001, 41011, 2)
			claude.Credentials["model_mapping"] = map[string]any{native: "claude-haiku-5"}
			if tc.nativeFirst {
				grok.Priority = 5
			}
			accounts := []*service.Account{grok}
			if !tc.onlyGrok {
				accounts = append(accounts, claude)
			}
			h := newCompositePoolMessagesHarness(t, accounts)
			h.group.Platform = service.PlatformAnthropic
			h.group.ModelMapping = map[string]string{}
			if !tc.onlyGrok {
				h.group.ModelMapping["claude-sonnet-*"] = native
			}
			if !tc.disabled {
				h.group.ModelMapping["claude-sonnet-*@grok"] = target
			}
			if tc.fallback {
				h.group = &service.Group{ID: 41010, Hydrated: true, Status: service.StatusActive, Platform: service.PlatformAnthropic,
					ClaudeCodeOnly: true, FallbackGroupID: &h.group.ID,
					ModelMapping: map[string]string{"claude-sonnet-*@grok": "grok-4.6"}}
				h.groups[h.group.ID] = h.group
			}
			failure := func() *http.Response {
				return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"overloaded"}}`))}
			}
			h.openAIUpstream.respond = func(call compositePoolUpstreamCall, _ int) *http.Response {
				if tc.failover && !tc.nativeFirst {
					return failure()
				}
				if tc.path == "/v1/chat/completions" {
					return chatCompletionsOKResponse(target, 10, 4)
				}
				if tc.path == "/v1/responses" {
					return openAIResponsesOKResponse(target, 10, 4)
				}
				reply := strings.ReplaceAll(solToolsTestResponse, "gpt-6.1-sol", target)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + reply + "}\n\n"))}
			}
			h.gwUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				if tc.path == "/v1/messages/count_tokens" {
					return countTokensOKResponse()
				}
				if tc.failover && tc.nativeFirst {
					return failure()
				}
				return anthropicMessagesOKResponse()
			}
			path, body := tc.path, poolMessagesBody()
			switch path {
			case "":
				path = "/v1/messages"
			case "/v1/responses":
				body = poolResponsesBody()
			case "/v1/chat/completions":
				body = poolChatCompletionsBody()
			case "/v1/messages/count_tokens":
				body = poolCountTokensBody()
			}
			c, rec := h.newRequest(t, path, strings.ReplaceAll(body, "my-model", requested))
			switch path {
			case "/v1/messages":
				h.handler.Messages(c)
			case "/v1/messages/count_tokens":
				h.handler.CountTokens(c)
			case "/v1/responses":
				h.handler.Responses(c)
			case "/v1/chat/completions":
				h.handler.ChatCompletions(c)
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			ca, ga := h.gwUpstream.snapshot(), h.openAIUpstream.snapshot()
			if path == "/v1/messages/count_tokens" {
				if tc.nativeFirst {
					require.Len(t, ca, 1)
					require.Equal(t, native, gjson.GetBytes(ca[0].Body, "model").String())
				} else {
					require.Empty(t, ca)
				}
				require.Empty(t, ga)
				require.Positive(t, gjson.Get(rec.Body.String(), "input_tokens").Int())
				return
			}
			logs := h.usageRepo.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, &h.group.ID, logs[0].GroupID)
			require.Equal(t, requested, logs[0].RequestedModel)
			if !tc.disabled && !tc.unsupported && tc.nativeFirst == tc.failover {
				require.NotNil(t, logs[0].UpstreamModel)
				require.Equal(t, target, *logs[0].UpstreamModel)
			}
			if tc.nativeFirst || tc.disabled || tc.failover || tc.unsupported {
				require.Len(t, ca, 1)
				require.Equal(t, native, gjson.GetBytes(ca[0].Body, "model").String())
			} else {
				require.Empty(t, ca)
			}
			if !tc.disabled && !tc.unsupported && (!tc.nativeFirst || tc.failover) {
				require.Len(t, ga, 1)
				require.Equal(t, target, gjson.GetBytes(ga[0].Body, "model").String())
			} else {
				require.Empty(t, ga)
			}
		})
	}
}
