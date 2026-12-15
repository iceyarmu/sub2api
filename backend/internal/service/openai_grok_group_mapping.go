package service

import (
	"context"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

// These four reserved keys share the group's model_mapping storage. They are
// never generic wildcards: only an explicit GPT family can open the Grok pool.
func grokGroupMappingKey(source string) bool {
	switch source {
	case "gpt-*-astra", "gpt-*-sol", "gpt-*-terra", "gpt-*-luna":
		return true
	}
	return false
}

func (g *Group) GrokMappingTarget(model string) string {
	if g == nil || g.Platform != PlatformOpenAI || len(g.ModelMapping) == 0 {
		return ""
	}
	name, ok := strings.CutPrefix(strings.TrimSpace(model), "gpt-")
	i := strings.LastIndexByte(name, '-')
	if !ok || i <= 0 || strings.ContainsAny(name, "*/") {
		return ""
	}
	key := "gpt-*" + name[i:]
	if !grokGroupMappingKey(key) {
		return ""
	}
	return strings.TrimSpace(g.ModelMapping[key])
}

type openAIGrokPoolKey struct{}

type openAIGrokPool struct {
	requested string
	target    string
}

// WithOpenAIGrokPool adds only the two scheduling buckets. The caller still
// passes the normal OpenAI routing model to the scheduler. Account views give
// Grok its own target without changing the shared snapshot or request body.
func WithOpenAIGrokPool(ctx context.Context, key *APIKey, model string) context.Context {
	if ctx == nil || key == nil || key.GroupID == nil || key.Group == nil || *key.GroupID != key.Group.ID {
		return ctx
	}
	target := key.Group.GrokMappingTarget(model)
	if target == "" {
		return ctx
	}
	if forced, _ := ctx.Value(ctxkey.ForcePlatform).(string); forced != "" {
		return ctx
	}
	if _, resolved := ResolvedTargetPlatformFromContext(ctx); resolved || len(CompositeCandidatePlatformsFromContext(ctx)) != 0 {
		return ctx
	}
	// Bind the same authenticated group and original model for HTTP and WS
	// (the initial WS selection context predates setOpsRequestContext).
	ctx = context.WithValue(ctx, ctxkey.Group, key.Group)
	ctx = context.WithValue(ctx, ctxkey.Model, strings.TrimSpace(model))
	ctx = context.WithValue(ctx, openAIGrokPoolKey{}, openAIGrokPool{requested: strings.TrimSpace(model), target: target})
	return WithCompositeCandidatePlatforms(ctx, []string{PlatformOpenAI, PlatformGrok})
}

func grokPoolFromContext(ctx context.Context) openAIGrokPool {
	if ctx == nil {
		return openAIGrokPool{}
	}
	pool, _ := ctx.Value(openAIGrokPoolKey{}).(openAIGrokPool)
	return pool
}

func IsOpenAIGrokPool(ctx context.Context) bool {
	return grokPoolFromContext(ctx).target != ""
}

// Use the per-turn model once an attempt is pinned (a WebSocket may switch
// between two configured families). Ordinary OpenAI attempts keep their rules.
func resolveGroupModel(ctx context.Context, group *Group, model string) (string, bool) {
	model = strings.TrimSpace(model)
	if IsOpenAIGrokPool(ctx) {
		if platform, _ := ResolvedTargetPlatformFromContext(ctx); platform == PlatformGrok {
			target := group.GrokMappingTarget(model)
			return target, target != ""
		}
	}
	if grokGroupMappingKey(model) {
		return model, false
	}
	return resolveRequestedModelInMapping(group.ModelMapping, model)
}

func grokSchedulingTarget(ctx context.Context, account *Account) string {
	if account == nil || !account.IsGrok() {
		return ""
	}
	pool := grokPoolFromContext(ctx)
	if pool.target != "" {
		if _, pinned := ResolvedTargetPlatformFromContext(ctx); !pinned {
			return pool.target
		}
	}
	return ""
}

// IsGrokGroupTargetRateLimited checks the actual target both during selection
// and when a later WebSocket turn changes the target on the same account.
func (a *Account) IsGrokGroupTargetRateLimited(target string) bool {
	if target == "" || a == nil || !a.IsGrok() {
		return false
	}
	now := time.Now()
	blocked := func(model string) bool {
		return isGrokTeamModelRateLimited(a, model, now) || isGrokModelQuotaBlocked(a.ID, model, now)
	}
	if blocked(target) {
		return true
	}
	// The adapter canonicalizes aliases before sending the request. Cooldowns
	// may therefore be recorded against the upstream ID rather than the alias.
	canonical := xai.ResolveGrokTextResponsesModelID(target, grokDefaultResponsesModel)
	return canonical != target && (blocked(canonical) || a.isRateLimitActiveForKey(canonical))
}
