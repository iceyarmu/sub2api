import type { OpenAIMessagesDispatchModelConfig } from "@/types";

export interface MessagesDispatchMappingRow {
  claude_model: string;
  target_model: string;
}

export interface MessagesDispatchFormState {
  allow_messages_dispatch: boolean;
  opus_mapped_model: string;
  sonnet_mapped_model: string;
  haiku_mapped_model: string;
  fable_mapped_model: string;
  exact_model_mappings: MessagesDispatchMappingRow[];
}

export function supportsMessagesDispatchPlatform(platform: string): boolean {
  return supportsMessagesDispatchMappings(platform) || platform === "composite";
}

export function supportsMessagesDispatchMappings(platform: string): boolean {
  return platform === "openai" || platform === "grok";
}

export function createDefaultMessagesDispatchFormState(platform = "openai"): MessagesDispatchFormState {
  return {
    allow_messages_dispatch: false,
    opus_mapped_model: platform === "grok" ? "" : "gpt-5.4",
    sonnet_mapped_model: platform === "grok" ? "" : "gpt-5.3-codex",
    haiku_mapped_model: platform === "grok" ? "" : "gpt-5.4-mini",
    fable_mapped_model: "",
    exact_model_mappings: [],
  };
}

export function messagesDispatchConfigToFormState(
  config?: OpenAIMessagesDispatchModelConfig | null,
  platform = "openai",
): MessagesDispatchFormState {
  const defaults = createDefaultMessagesDispatchFormState(platform);
  const exactMappings = Object.entries(config?.exact_model_mappings || {})
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([claude_model, target_model]) => ({ claude_model, target_model }));

  return {
    allow_messages_dispatch: false,
    opus_mapped_model:
      config?.opus_mapped_model?.trim() || defaults.opus_mapped_model,
    sonnet_mapped_model:
      config?.sonnet_mapped_model?.trim() || defaults.sonnet_mapped_model,
    haiku_mapped_model:
      config?.haiku_mapped_model?.trim() || defaults.haiku_mapped_model,
    fable_mapped_model:
      config?.fable_mapped_model?.trim() || defaults.fable_mapped_model,
    exact_model_mappings: exactMappings,
  };
}

export function serializeGroupMessagesDispatch<
  T extends MessagesDispatchFormState & { platform: string },
>(form: T) {
  const {
    opus_mapped_model,
    sonnet_mapped_model,
    haiku_mapped_model,
    fable_mapped_model,
    exact_model_mappings,
    ...group
  } = form;

  const config: OpenAIMessagesDispatchModelConfig | undefined =
    supportsMessagesDispatchMappings(group.platform)
      ? {
          opus_mapped_model: opus_mapped_model.trim(),
          sonnet_mapped_model: sonnet_mapped_model.trim(),
          haiku_mapped_model: haiku_mapped_model.trim(),
          fable_mapped_model: fable_mapped_model.trim(),
          exact_model_mappings: Object.fromEntries(
            exact_model_mappings
              .map((row) => [row.claude_model.trim(), row.target_model.trim()] as const)
              .filter(([claudeModel, targetModel]) => claudeModel && targetModel),
          ),
        }
      : undefined;

  return { ...group, messages_dispatch_model_config: config };
}

export function resetMessagesDispatchFormState(
  target: MessagesDispatchFormState,
  platform = "openai",
): void {
  const defaults = createDefaultMessagesDispatchFormState(platform);
  target.allow_messages_dispatch = defaults.allow_messages_dispatch;
  target.opus_mapped_model = defaults.opus_mapped_model;
  target.sonnet_mapped_model = defaults.sonnet_mapped_model;
  target.haiku_mapped_model = defaults.haiku_mapped_model;
  target.fable_mapped_model = defaults.fable_mapped_model;
  target.exact_model_mappings = [];
}
