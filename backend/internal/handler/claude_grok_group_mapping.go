package handler

import (
	"context"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Grok has no native count_tokens endpoint. Select using the Claude pool and
// reuse the Grok local estimator only after checking the selected platform.
func (h *GatewayHandler) countClaudeGrokPoolTokens(c *gin.Context, key *service.APIKey, subscription *service.UserSubscription, parsed *service.ParsedRequest, sessionHash string) {
	ctx := c.Request.Context()
	schedKey := key
	if group, _ := ctx.Value(ctxkey.Group).(*service.Group); group != nil && group.ID != derefGroupID(key.GroupID) {
		schedKey = cloneAPIKeyWithGroup(key, group)
	}
	model := parsed.Model
	denials := newCompositePoolPlatformDenials()
	excluded := make(map[int64]struct{})
	var failure compositePoolAttemptPolicyFailure
	for {
		account, err := h.gatewayService.SelectAccountForModelWithExclusions(ctx, schedKey.GroupID, sessionHash, model, excluded)
		if err != nil || account == nil {
			if failure.denied() {
				break
			}
			cls := classifyNoAccountErrorFromGin(c, h.gatewayService, schedKey, model, model, service.PlatformAnthropic)
			h.errorResponse(c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		attempt := evaluateCompositePoolAttemptPolicyForBillingGroup(ctx, h.billingCacheService, h.openAIGatewayService, key, schedKey, subscription, account, model, false)
		if attempt.Failure.denied() {
			h.gatewayService.ReleaseAccountSession(context.Background(), account, sessionHash)
			excluded[account.ID] = struct{}{}
			failure = attempt.Failure
			if failure.deniesPlatform() {
				denials.deny(account.Platform)
				var ok bool
				ctx, ok = compositePoolSelectionRetryContext(ctx, denials)
				if !ok {
					break
				}
			}
			continue
		}
		setOpsSelectedAccount(c, account.ID, account.Platform)
		if attempt.Mapping.GroupMapped {
			if err := parsed.ReplaceBody(h.gatewayService.ReplaceModelInBody(parsed.Body.Bytes(), attempt.Mapping.MappedModel)); err != nil {
				h.gatewayService.ReleaseAccountSession(context.Background(), account, sessionHash)
				h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
				return
			}
		}
		if account.IsGrok() {
			err = h.openAIGatewayService.ForwardCountTokensAsAnthropic(attempt.AttemptCtx, c, account, parsed.Body.Bytes(), "")
		} else {
			err = h.gatewayService.ForwardCountTokens(attempt.AttemptCtx, c, account, parsed)
		}
		if err != nil {
			h.gatewayService.ReleaseAccountSession(context.Background(), account, sessionHash)
		}
		return
	}
	respondCompositePoolAttemptPolicyFailure(c, failure, h.errorResponse)
}
