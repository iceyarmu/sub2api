package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const (
	defaultOpenAIMessagesDispatchOpusMappedModel   = "gpt-5.4"
	defaultOpenAIMessagesDispatchSonnetMappedModel = "gpt-5.3-codex"
	defaultOpenAIMessagesDispatchHaikuMappedModel  = "gpt-5.4-mini"
)

func normalizeOpenAIMessagesDispatchMappedModel(model string) string {
	model = NormalizeOpenAICompatRequestedModel(strings.TrimSpace(model))
	return strings.TrimSpace(model)
}

func normalizeOpenAIMessagesDispatchModelConfig(cfg OpenAIMessagesDispatchModelConfig) OpenAIMessagesDispatchModelConfig {
	out := OpenAIMessagesDispatchModelConfig{
		OpusMappedModel:   normalizeOpenAIMessagesDispatchMappedModel(cfg.OpusMappedModel),
		SonnetMappedModel: normalizeOpenAIMessagesDispatchMappedModel(cfg.SonnetMappedModel),
		HaikuMappedModel:  normalizeOpenAIMessagesDispatchMappedModel(cfg.HaikuMappedModel),
		FableMappedModel:  normalizeOpenAIMessagesDispatchMappedModel(cfg.FableMappedModel),
	}

	if len(cfg.ExactModelMappings) > 0 {
		out.ExactModelMappings = make(map[string]string, len(cfg.ExactModelMappings))
		for requestedModel, mappedModel := range cfg.ExactModelMappings {
			requestedModel = strings.TrimSpace(requestedModel)
			mappedModel = normalizeOpenAIMessagesDispatchMappedModel(mappedModel)
			if requestedModel == "" || mappedModel == "" {
				continue
			}
			out.ExactModelMappings[requestedModel] = mappedModel
		}
		if len(out.ExactModelMappings) == 0 {
			out.ExactModelMappings = nil
		}
	}

	return out
}

func claudeMessagesDispatchFamily(model string) string {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if !strings.HasPrefix(normalized, "claude") {
		return ""
	}
	switch {
	case strings.HasPrefix(normalized, "claude-fable-"):
		return "fable"
	case strings.Contains(normalized, "opus"):
		return "opus"
	case strings.Contains(normalized, "sonnet"):
		return "sonnet"
	case strings.Contains(normalized, "haiku"):
		return "haiku"
	default:
		return ""
	}
}

func (g *Group) ResolveMessagesDispatchModel(requestedModel string) string {
	model, _ := g.ResolveMessagesDispatchTarget(requestedModel)
	return model
}

// ResolveMessagesDispatchTarget reports whether the target came from an explicit group rule.
func (g *Group) ResolveMessagesDispatchTarget(requestedModel string) (string, bool) {
	if g == nil {
		return "", false
	}
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		return "", false
	}

	// 国产供应商 / OpenCode 分组:调度级模型映射不适用(其配置被 sanitize 置空,
	// 且下方的 gpt-5.x 默认值是 openai 专属,发给这些上游必错)。模型改写完全
	// 交给账号级 model_mapping;Anthropic 协议上游本身接受 claude-* 模型名。
	if IsMultiProtocolAPIKeyProvider(g.Platform) {
		return "", false
	}

	cfg := normalizeOpenAIMessagesDispatchModelConfig(g.MessagesDispatchModelConfig)
	if mappedModel := strings.TrimSpace(cfg.ExactModelMappings[requestedModel]); mappedModel != "" {
		return mappedModel, true
	}

	family := claudeMessagesDispatchFamily(requestedModel)
	var configured, fallback string
	switch family {
	case "opus":
		configured, fallback = cfg.OpusMappedModel, defaultOpenAIMessagesDispatchOpusMappedModel
	case "sonnet":
		configured, fallback = cfg.SonnetMappedModel, defaultOpenAIMessagesDispatchSonnetMappedModel
	case "haiku":
		configured, fallback = cfg.HaikuMappedModel, defaultOpenAIMessagesDispatchHaikuMappedModel
	case "fable":
		configured = cfg.FableMappedModel
	default:
		return "", false
	}
	if configured != "" {
		return configured, true
	}
	if g.Platform == PlatformGrok {
		opts := xai.RuntimeModelMappingOptions()
		if opts.EnableCrossClientMap {
			return xai.ModelMappingWithOptions(opts)["claude-*"], false
		}
		return "", false
	}
	return fallback, false
}

func sanitizeGroupMessagesDispatchFields(g *Group) {
	if g == nil || g.Platform == PlatformOpenAI {
		return
	}
	g.DefaultMappedModel = ""
	if g.Platform == PlatformGrok {
		return
	}
	if g.Platform != PlatformComposite {
		g.AllowMessagesDispatch = false
	}
	g.MessagesDispatchModelConfig = OpenAIMessagesDispatchModelConfig{}
}
