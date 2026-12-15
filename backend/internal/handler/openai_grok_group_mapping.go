package handler

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func prepareOpenAITextPool(c *gin.Context, apiKey *service.APIKey, model string) {
	ensureCompositeTargetPlatform(c, apiKey, model)
	bindOpenAIGrokPool(c, apiKey, model)
}

func bindOpenAIGrokPool(c *gin.Context, apiKey *service.APIKey, model string) {
	ctx := service.WithOpenAIGrokPool(c.Request.Context(), apiKey, model)
	if service.IsOpenAIGrokPool(ctx) {
		c.Request = c.Request.WithContext(ctx)
	}
}

// Unlike composite groups, OpenAI groups keep their normal scheduling model.
// Both pools re-evaluate the mapping and quota for the selected account.
func openAIAccountPoolAttemptApplies(c *gin.Context, apiKey *service.APIKey) bool {
	return service.IsOpenAIGrokPool(c.Request.Context()) || compositePoolAttemptPolicyApplies(c, apiKey)
}

// A pinned WebSocket account may serve a different family on the next turn.
// Recheck its target, channel and platform quota without charging RPM twice.
func (h *OpenAIGatewayHandler) checkOpenAIGrokPoolTurn(ctx context.Context, key *service.APIKey, subscription *service.UserSubscription, account *service.Account, model string) error {
	ctx = context.WithValue(ctx, ctxkey.Model, model)
	if account.IsGrok() {
		target := key.Group.GrokMappingTarget(model)
		if target == "" || !account.IsModelSupported(target) ||
			account.IsGrokGroupTargetRateLimited(target) || !account.IsSchedulableForModelWithContext(ctx, target) {
			return newOpenAIWSUnsupportedModelSwitchError(model)
		}
	}
	if h.gatewayService.CompositePoolAttemptChannelRestricted(ctx, key.GroupID, account, model, false) {
		return newOpenAIWSUnsupportedModelSwitchError(model)
	}
	if err := compositePoolAttemptQuotaError(h.billingCacheService, ctx, key, subscription, account.Platform); err != nil {
		return service.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "billing check failed", err)
	}
	return nil
}

// Counting has no generation slot or usage record, but still needs the
// selected platform's quota and channel checks after deferred admission.
func (h *OpenAIGatewayHandler) selectTokenCountAccount(c *gin.Context, key *service.APIKey, subscription *service.UserSubscription, sessionHash, requested, routing string, write func(*gin.Context, int, string, string)) (*service.Account, error) {
	ctx := c.Request.Context()
	platform := openAICompatibleRequestPlatform(ctx, key)
	selectAccount := func() (*service.Account, error) {
		return h.gatewayService.SelectAccountForTokenCount(ctx, key.GroupID, sessionHash, routing, service.OpenAIEndpointCapabilityChatCompletions, platform)
	}
	if !service.IsOpenAIGrokPool(ctx) {
		return selectAccount()
	}
	denials := newCompositePoolPlatformDenials()
	var failure compositePoolAttemptPolicyFailure
	for {
		account, err := selectAccount()
		if err != nil || account == nil {
			if !failure.denied() {
				return account, err
			}
			break
		}
		attempt := evaluateCompositePoolAttemptPolicy(ctx, h.billingCacheService, h.gatewayService, key, subscription, account, requested, false)
		if !attempt.Failure.denied() {
			c.Request = c.Request.WithContext(attempt.AttemptCtx)
			return account, nil
		}
		failure = attempt.Failure
		if !failure.deniesPlatform() {
			break
		}
		denials.deny(account.Platform)
		var ok bool
		ctx, ok = compositePoolSelectionRetryContext(ctx, denials)
		if !ok {
			break
		}
	}
	respondCompositePoolAttemptPolicyFailure(c, failure, write)
	c.Abort()
	return nil, nil
}
