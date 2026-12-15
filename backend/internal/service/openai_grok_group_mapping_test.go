//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestOpenAIGrokPoolMappingRules(t *testing.T) {
	mapping, err := normalizeGroupModelMapping(PlatformOpenAI, map[string]string{
		" gpt-*-astra ": " grok-4.7 ", "gpt-*-sol": "grok-4.6", "gpt-*-terra": "grok-4.5", "gpt-*-luna": "grok-4.3", "gpt-*": "gpt-5.4",
	})
	require.NoError(t, err)
	group := &Group{ID: 7, Platform: PlatformOpenAI, ModelMapping: mapping}
	key := &APIKey{GroupID: &group.ID, Group: group}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	for requested, target := range map[string]string{
		"gpt-6.3-astra": "grok-4.7", "gpt-6.1-sol": "grok-4.6", "gpt-5.6-terra": "grok-4.5", "gpt-6-luna": "grok-4.3",
	} {
		base := WithOpenAIGrokPool(context.WithValue(ctx, ctxkey.Model, requested), key, requested)
		require.ElementsMatch(t, []string{PlatformOpenAI, PlatformGrok}, CompositeCandidatePlatformsFromContext(base))
		require.Empty(t, QuotaPlatform(base, key))
		for platform, want := range map[string]string{PlatformOpenAI: "gpt-5.4", PlatformGrok: target} {
			attempt := WithResolvedTargetPlatform(base, platform)
			require.Equal(t, platform, QuotaPlatform(attempt, key))
			result := applyGroupModelMapping(attempt, 7, requested, ChannelMappingResult{ChannelID: 11, MappedModel: "channel-override", BillingModelSource: BillingModelSourceRequested})
			require.True(t, result.GroupMapped)
			require.Equal(t, want, result.MappedModel)
			usage := result.ToUsageFields(requested, want)
			require.Equal(t, int64(11), usage.ChannelID)
			require.Equal(t, requested, usage.OriginalModel)
			require.Equal(t, BillingModelSourceRequested, usage.BillingModelSource)
			require.Equal(t, requested+"→"+want, usage.ModelMappingChain)
		}
	}
	for _, model := range []string{"grok-4.7", "gpt-6", "gpt-6.3-astra-max", "gpt-6.3-astra-2026-12-11", "gpt--sol", "gpt-*-sol", "openai/gpt-6.1-sol", "gpt-6-lunar", "claude-6-sol"} {
		require.Same(t, ctx, WithOpenAIGrokPool(ctx, key, model), model)
	}
	group.ModelMapping, err = normalizeGroupModelMapping(PlatformOpenAI, map[string]string{"gpt-*-sol": "  ", "gpt-*": "x"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"gpt-*": "x"}, group.ModelMapping)
	require.Same(t, ctx, WithOpenAIGrokPool(ctx, key, "gpt-6-sol"))
	_, err = normalizeGroupModelMapping(PlatformAnthropic, mapping)
	require.Error(t, err)
	_, err = normalizeGroupModelMapping(PlatformOpenAI, map[string]string{"gpt-*-foo": "x"})
	require.Error(t, err)
	_, err = normalizeGroupModelMapping(PlatformOpenAI, map[string]string{"gpt-*-sol": "grok-*"})
	require.Error(t, err)
}

func TestOpenAIGrokPoolSchedulers(t *testing.T) {
	const requested = "gpt-6.3-astra"
	const target = "grok-4.7"
	group := &Group{ID: 7, Platform: PlatformOpenAI, ModelMapping: map[string]string{"gpt-*-astra": target}}
	key := &APIKey{GroupID: &group.ID, Group: group}
	base := context.WithValue(context.Background(), ctxkey.Group, group)
	base = context.WithValue(base, ctxkey.Model, requested)
	ctx := WithOpenAIGrokPool(base, key, requested)
	for _, advanced := range []string{"true", "false"} {
		t.Run("advanced="+advanced, func(t *testing.T) {
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			accounts := []Account{
				{ID: 8088001, Platform: PlatformGrok, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{7}, Credentials: map[string]any{"model_mapping": map[string]any{target: "grok-4.3"}}},
				{ID: 8088002, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{7}},
			}
			grokID := accounts[0].ID
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts},
				cache: &schedulerTestGatewayCache{}, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}), rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(advanced)}
			require.Equal(t, advanced == "true", svc.isOpenAIAdvancedSchedulerEnabled(ctx))
			selectOne := func(c context.Context, excluded int64, want string) {
				t.Helper()
				selection, _, err := svc.SelectAccountWithScheduler(c, key.GroupID, "", "", requested, map[int64]struct{}{excluded: {}}, OpenAIUpstreamTransportAny, false)
				if want == "" {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				if selection.ReleaseFunc != nil {
					defer selection.ReleaseFunc()
				}
				require.Equal(t, want, selection.Account.Platform)
				if want == PlatformGrok {
					require.Equal(t, target, selection.Account.GetMappedModel(requested))
				}
			}
			selectOne(ctx, accounts[1].ID, PlatformGrok)
			selectOne(base, accounts[1].ID, "")
			selectOne(WithCompositePoolDeniedPlatforms(ctx, []string{PlatformGrok}), 0, PlatformOpenAI)
			require.Empty(t, accounts[0].grokGroupTarget)
			require.Equal(t, "grok-4.3", accounts[0].GetMappedModel(target))
			group.ModelMapping["gpt-*-astra"] = "grok-4.6"
			selectOne(WithOpenAIGrokPool(base, key, requested), accounts[1].ID, "")
			group.ModelMapping["gpt-*-astra"] = target
			markGrokModelQuotaBlock(grokID, target, time.Now().Add(time.Hour))
			defer func() {
				globalGrokModelQuotaBlocks.mu.Lock()
				delete(globalGrokModelQuotaBlocks.items, grokModelQuotaBlockKey(grokID, target))
				globalGrokModelQuotaBlocks.mu.Unlock()
			}()
			selectOne(ctx, 0, PlatformOpenAI)
			selectOne(ctx, accounts[1].ID, "")
			require.True(t, accounts[0].IsGrokGroupTargetRateLimited("grok-4.7-latest"))
			require.False(t, accounts[0].IsGrokGroupTargetRateLimited("grok-4.6"))
		})
	}
}
