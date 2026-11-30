-- Existing Grok groups had unconditional Messages access before the group toggle.
UPDATE groups SET allow_messages_dispatch = true
WHERE platform = 'grok' AND allow_messages_dispatch = false;
