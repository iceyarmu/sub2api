//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestClaudeGrokPoolRules(t *testing.T) {
	rules, err := normalizeGroupModelMapping(PlatformAnthropic, map[string]string{
		"claude-fable-*@grok": " grok-4.7 ", "claude-opus-*@grok": "grok-4.6",
		"claude-sonnet-*@grok": "grok-4.5", "claude-haiku-*@grok": "grok-4.3",
		"claude-opus-*": "claude-opus-4-8",
	})
	require.NoError(t, err)
	group := &Group{ID: 123, Platform: PlatformAnthropic, ModelMapping: rules}
	key := &APIKey{GroupID: &group.ID, Group: group}
	gateway := &GatewayService{}
	base := context.WithValue(context.Background(), ctxkey.Group, group)
	for model, want := range map[string]string{
		"claude-fable-5-2": "grok-4.7", "claude-opus-5[1m]": "grok-4.6", "claude-sonnet-4-5-20250929": "grok-4.5",
		"claude-3-5-sonnet-20241022": "grok-4.5", "claude-haiku-4-5": "grok-4.3",
	} {
		ctx, mapping := gateway.ResolveRequestModelMapping(base, key.GroupID, model)
		require.True(t, IsClaudeGrokPool(ctx), model)
		require.False(t, IsOpenAIGrokPool(ctx))
		require.Empty(t, QuotaPlatform(ctx, key))
		require.Equal(t, want, applyGroupModelMapping(WithResolvedTargetPlatform(ctx, PlatformGrok), group.ID, model, mapping).MappedModel)
		require.Equal(t, PlatformGrok, QuotaPlatform(WithResolvedTargetPlatform(ctx, PlatformGrok), key))
		require.Equal(t, PlatformAnthropic, QuotaPlatform(WithResolvedTargetPlatform(ctx, PlatformAnthropic), key))
		require.False(t, IsClaudeGrokPool(WithoutCompositeRouteContext(ctx)))
		if model == "claude-opus-5[1m]" {
			require.Equal(t, "claude-opus-4-8", mapping.MappedModel)
		} else {
			require.False(t, mapping.Mapped)
		}
	}
	for _, model := range []string{"claude-mythos-5-2", "claude-sonnetish-4", "grok-4.7", "gpt-6-sol", "claude-opus-*@grok", "vendor/claude-opus-4-6"} {
		ctx, _ := gateway.ResolveRequestModelMapping(base, key.GroupID, model)
		require.False(t, IsClaudeGrokPool(ctx), model)
	}
	forced, _ := gateway.ResolveRequestModelMapping(context.WithValue(base, ctxkey.ForcePlatform, PlatformAntigravity), key.GroupID, "claude-opus-5")
	require.False(t, IsClaudeGrokPool(forced))
	ctx, _ := gateway.ResolveRequestModelMapping(base, key.GroupID, "claude-fable-5")
	anti := &Account{Platform: PlatformAntigravity}
	require.False(t, genericCompositePoolAllowsAccount(ctx, anti))
	anti.Extra = map[string]any{"mixed_scheduling": true}
	require.True(t, genericCompositePoolAllowsAccount(ctx, anti))
	grok := &Account{ID: 78484, Platform: PlatformGrok, Type: AccountTypeAPIKey}
	require.False(t, genericCompositePoolAllowsAccount(WithCompositePoolDeniedPlatforms(ctx, []string{PlatformGrok}), grok))
	require.Equal(t, "grok-4.7", accountForGroupModelMapping(ctx, grok).GetMappedModel("claude-fable-5"))
	require.Empty(t, grok.grokGroupTarget)
	_, err = normalizeGroupModelMapping(PlatformOpenAI, rules)
	require.Error(t, err)
	rules["claude-sonnet-*@grok"] = "  "
	group.ModelMapping, err = normalizeGroupModelMapping(PlatformAnthropic, rules)
	require.NoError(t, err)
	require.Empty(t, group.GrokMappingTarget("claude-sonnet-4-6"))
	require.Equal(t, "grok-4.7", group.GrokMappingTarget("claude-fable-5"))
}

func TestClaudeGrokPoolLoadAwareSticky(t *testing.T) {
	group := &Group{ID: 48123, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true,
		ModelMapping: map[string]string{"claude-sonnet-*@grok": "grok-4.7"}}
	accounts := []Account{
		genericPoolTestAccount(88510, PlatformAnthropic, group.ID, 5, nil, nil),
		genericPoolTestAccount(88511, PlatformGrok, group.ID, 1, nil, nil),
		genericPoolTestAccount(88512, PlatformGrok, group.ID+1, 0, nil, nil),
	}
	cfg := &config.Config{}
	cfg.Gateway.Scheduling.LoadBatchEnabled = true
	svc, _ := newGenericPoolTestService(accounts, group, &compositePoolTestCache{}, cfg)
	svc.accountRepo = newGroupAwareMockRepo(accounts)
	svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{})
	base := context.WithValue(context.Background(), ctxkey.Group, group)
	const session = "claude-grok-sticky"
	selectModel := func(model string, wantID int64) {
		t.Helper()
		ctx, _ := svc.ResolveRequestModelMapping(base, &group.ID, model)
		result, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, session, model, nil, "", 0)
		require.NoError(t, err)
		if result.ReleaseFunc != nil {
			defer result.ReleaseFunc()
		}
		require.Equal(t, wantID, result.Account.ID)
	}
	selectModel("claude-sonnet-4-6", 88511)
	require.NoError(t, svc.BindStickySession(base, &group.ID, session, 88511))
	selectModel("claude-haiku-4-5", 88510)
	require.NoError(t, svc.BindStickySession(base, &group.ID, session, 88510))
	selectModel("claude-sonnet-4-6", 88510)
}

func TestClaudeGrokPoolUpstreamChannelRestriction(t *testing.T) {
	const requested = "claude-sonnet-4-6"
	group := &Group{ID: 7, Platform: PlatformAnthropic, ModelMapping: map[string]string{
		"claude-sonnet-*": "claude-sonnet-4-5", "claude-sonnet-*@grok": "grok-4.7",
	}}
	ctx := withGrokGroupPool(context.Background(), group, requested)
	for platform, target := range map[string]string{PlatformAnthropic: "claude-sonnet-4-5", PlatformGrok: "grok-4.7"} {
		t.Run(platform, func(t *testing.T) {
			const alias = "other-model"
			acc := &Account{Platform: platform, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"model_mapping": map[string]any{target: alias}}}
			for _, allowed := range []string{target, alias} {
				channel := Channel{ID: 12, Status: StatusActive, GroupIDs: []int64{group.ID}, RestrictModels: true,
					BillingModelSource: BillingModelSourceUpstream, ModelPricing: []ChannelModelPricing{{Platform: PlatformAnthropic, Models: []string{allowed}}}}
				svc := &OpenAIGatewayService{channelService: newTestChannelService(makeStandardRepo(channel, map[int64]string{group.ID: group.Platform}))}
				restricted := svc.CompositePoolAttemptChannelRestricted(WithResolvedTargetPlatform(ctx, platform), &group.ID, acc, requested, false)
				require.Equal(t, allowed != target, restricted, "allowed=%s", allowed)
			}
			require.Equal(t, alias, acc.GetMappedModel(target))
		})
	}
}
