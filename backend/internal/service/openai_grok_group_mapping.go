package service

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

// The @grok suffix keeps ordinary Claude prefix rules (claude-opus-*) intact.
// These reserved keys contain an internal wildcard, so no previous rule collides.
func grokGroupMappingKey(platform, source string) bool {
	switch source {
	case "gpt-*-astra", "gpt-*-sol", "gpt-*-terra", "gpt-*-luna":
		return platform == PlatformOpenAI
	case "claude-fable-*@grok", "claude-opus-*@grok", "claude-sonnet-*@grok", "claude-haiku-*@grok":
		return platform == PlatformAnthropic
	}
	return false
}

// Accept both claude-sonnet-4-6 and legacy claude-3-5-sonnet-20241022 IDs.
var claudeGrokFamily = regexp.MustCompile(`^claude-(?:[0-9]+(?:[.][0-9]+)?-)*(fable|opus|sonnet|haiku)(?:-[a-z0-9][a-z0-9.-]*)?(?:\[1m\])?$`)

func (g *Group) GrokMappingTarget(model string) string {
	if g == nil || len(g.ModelMapping) == 0 {
		return ""
	}
	if g.Platform == PlatformAnthropic {
		match := claudeGrokFamily.FindStringSubmatch(strings.ToLower(strings.TrimSpace(model)))
		if match == nil {
			return ""
		}
		return strings.TrimSpace(g.ModelMapping["claude-"+match[1]+"-*@grok"])
	}
	name, ok := strings.CutPrefix(strings.TrimSpace(model), "gpt-")
	i := strings.LastIndexByte(name, '-')
	if !ok || i <= 0 || strings.ContainsAny(name, "*/") {
		return ""
	}
	key := "gpt-*" + name[i:]
	if !grokGroupMappingKey(g.Platform, key) {
		return ""
	}
	return strings.TrimSpace(g.ModelMapping[key])
}

type grokGroupPoolKey struct{}

type grokGroupPool struct {
	platform  string
	requested string
	target    string
}

// WithOpenAIGrokPool adds only the two scheduling buckets. The caller still
// passes the normal OpenAI routing model to the scheduler. Account views give
// Grok its own target without changing the shared snapshot or request body.
func WithOpenAIGrokPool(ctx context.Context, key *APIKey, model string) context.Context {
	if ctx == nil || key == nil || key.GroupID == nil || key.Group == nil || key.Group.Platform != PlatformOpenAI || *key.GroupID != key.Group.ID {
		return ctx
	}
	return withGrokGroupPool(ctx, key.Group, model)
}

func withGrokGroupPool(ctx context.Context, group *Group, model string) context.Context {
	target := group.GrokMappingTarget(model)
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
	ctx = context.WithValue(ctx, ctxkey.Group, group)
	ctx = context.WithValue(ctx, ctxkey.Model, strings.TrimSpace(model))
	ctx = context.WithValue(ctx, grokGroupPoolKey{}, grokGroupPool{platform: group.Platform, requested: strings.TrimSpace(model), target: target})
	platforms := []string{group.Platform, PlatformGrok}
	if group.Platform == PlatformAnthropic {
		// Keep existing opt-in Antigravity candidates in Claude groups.
		platforms = append(platforms, PlatformAntigravity)
	}
	return WithCompositeCandidatePlatforms(ctx, platforms)
}

func grokPoolFromContext(ctx context.Context) grokGroupPool {
	if ctx == nil {
		return grokGroupPool{}
	}
	pool, _ := ctx.Value(grokGroupPoolKey{}).(grokGroupPool)
	return pool
}

func IsOpenAIGrokPool(ctx context.Context) bool {
	return grokPoolFromContext(ctx).platform == PlatformOpenAI
}

func IsClaudeGrokPool(ctx context.Context) bool {
	return grokPoolFromContext(ctx).platform == PlatformAnthropic
}

// ResolveRequestModelMapping may already have opened the fallback group's
// own pool. Never carry a different group's candidates into the fallback.
func routeContextForFallbackGroup(ctx context.Context, group *Group) context.Context {
	if current, _ := ctx.Value(ctxkey.Group).(*Group); IsClaudeGrokPool(ctx) && group != nil && current != nil && current.ID == group.ID {
		return ctx
	}
	return WithoutCompositeRouteContext(ctx)
}

// Use the per-turn model once an attempt is pinned (a WebSocket may switch
// between two configured families). Ordinary OpenAI attempts keep their rules.
func resolveGroupModel(ctx context.Context, group *Group, model string) (string, bool) {
	model = strings.TrimSpace(model)
	if grokPoolFromContext(ctx).target != "" {
		if platform, _ := ResolvedTargetPlatformFromContext(ctx); platform == PlatformGrok {
			target := group.GrokMappingTarget(model)
			return target, target != ""
		}
	}
	if grokGroupMappingKey(group.Platform, model) {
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
