package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// invalid_encrypted_content 失效密文 lineage。
//
// 上游判定某轮请求中的加密 reasoning/compaction 项不可解后，同一失效密文会随
// 客户端维护的会话历史在后续每一轮重新出现，重复触发"整包被拒→剥离→重试/
// 重连"。这里按会话记录已被上游拒绝过的 encrypted_content 摘要
// （OpenAIWSStateStore，带 TTL 与容量自保护）；后续请求进场时仅剥离摘要命中
// 的项，新生成的密文摘要不同，不会被误删。

const openAIWSFallbackReasonInvalidEncryptedContent = "invalid_encrypted_content"

// openAIWSIngressSessionHashContextKey 在 gin context 中携带 ingress 会话哈希，
// 供 HTTP bridge turn 内的 lineage 记录复用同一会话键。
const openAIWSIngressSessionHashContextKey = "openai_ws_ingress_session_hash"

func openAIEncryptedContentDigest(encrypted string) string {
	sum := sha256.Sum256([]byte(encrypted))
	return hex.EncodeToString(sum[:])
}

// openAIEncryptedLineageItemType 限定 lineage 覆盖的项类型，与剥离端
// sanitizeEncryptedReasoningInputItem 能处理的类型对称；其他类型即使携带
// encrypted_content 也不收摘要，避免记入永远剥不掉的摘要后每轮空转解码。
func openAIEncryptedLineageItemType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "reasoning", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

// collectOpenAIEncryptedContentDigestsRaw 收集 input 中 lineage 覆盖类型所携
// 密文的摘要。payload 须遵守 replay 所有权不变式（零拷贝视图解析）。
func collectOpenAIEncryptedContentDigestsRaw(payload []byte) []string {
	if len(payload) == 0 {
		return nil
	}
	input := gjson.Get(openAIWSPayloadStringView(payload), "input")
	if !input.Exists() {
		return nil
	}
	var digests []string
	appendItem := func(item gjson.Result) {
		if !openAIEncryptedLineageItemType(item.Get("type").String()) {
			return
		}
		encrypted := item.Get("encrypted_content")
		if encrypted.Type == gjson.String && encrypted.String() != "" {
			digests = append(digests, openAIEncryptedContentDigest(encrypted.String()))
		}
	}
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			appendItem(item)
			return true
		})
		return digests
	}
	if input.IsObject() {
		appendItem(input)
	}
	return digests
}

// stripOpenAIInvalidEncryptedContentItems 剥离 input 中摘要命中 invalid 的密文
// 项，剥离语义与 trimOpenAIEncryptedReasoningItems 对齐：reasoning 仅剥
// encrypted_content（连带 content:null 清理与空骨架删除），compaction/
// compaction_summary 整项删除。返回被改写的项数。
func stripOpenAIInvalidEncryptedContentItems(reqBody map[string]any, invalid map[string]struct{}) int {
	if len(reqBody) == 0 || len(invalid) == 0 {
		return 0
	}
	inputValue, has := reqBody["input"]
	if !has {
		return 0
	}
	stripped := 0
	stripItem := func(item any) (next any, changed bool, keep bool) {
		inputItem, ok := item.(map[string]any)
		if !ok {
			return item, false, true
		}
		encrypted, ok := inputItem["encrypted_content"].(string)
		if !ok || encrypted == "" {
			return item, false, true
		}
		if _, hit := invalid[openAIEncryptedContentDigest(encrypted)]; !hit {
			return item, false, true
		}
		return sanitizeEncryptedReasoningInputItem(item)
	}
	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		for _, item := range input {
			nextItem, changed, keep := stripItem(item)
			if changed {
				stripped++
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if stripped == 0 {
			return 0
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return stripped
		}
		reqBody["input"] = filtered
		return stripped
	case map[string]any:
		nextItem, changed, keep := stripItem(input)
		if !changed {
			return 0
		}
		if !keep {
			delete(reqBody, "input")
			return 1
		}
		nextMap, ok := nextItem.(map[string]any)
		if !ok {
			return 0
		}
		reqBody["input"] = nextMap
		return 1
	default:
		return 0
	}
}

// openAIRawPayloadHasInvalidEncryptedContent 探测 raw payload 是否携带命中
// invalid 摘要的密文项；零命中的常态路径不做任何改写。payload 须遵守 replay
// 所有权不变式（零拷贝视图解析）。
func openAIRawPayloadHasInvalidEncryptedContent(payload []byte, invalid map[string]struct{}) bool {
	if len(payload) == 0 || len(invalid) == 0 {
		return false
	}
	input := gjson.Get(openAIWSPayloadStringView(payload), "input")
	if !input.Exists() {
		return false
	}
	hit := false
	checkItem := func(item gjson.Result) bool {
		encrypted := item.Get("encrypted_content")
		if encrypted.Type != gjson.String || encrypted.String() == "" {
			return false
		}
		_, matched := invalid[openAIEncryptedContentDigest(encrypted.String())]
		return matched
	}
	if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			if checkItem(item) {
				hit = true
				return false
			}
			return true
		})
		return hit
	}
	if input.IsObject() {
		return checkItem(input)
	}
	return false
}

// stripOpenAIInvalidEncryptedContentFromReplayItems 对 replay 历史序列做同款
// 剥离。有改动时返回新头数组，命中项以重写后的新正文整体替换（遵守 replay
// 所有权不变式，原正文不被修改）；未命中时原样返回。
func stripOpenAIInvalidEncryptedContentFromReplayItems(items []json.RawMessage, invalid map[string]struct{}) ([]json.RawMessage, int) {
	if len(items) == 0 || len(invalid) == 0 {
		return items, 0
	}
	hit := false
	for _, item := range items {
		encrypted := gjson.Get(openAIWSPayloadStringView(item), "encrypted_content")
		if encrypted.Type != gjson.String || encrypted.String() == "" {
			continue
		}
		if _, matched := invalid[openAIEncryptedContentDigest(encrypted.String())]; matched {
			hit = true
			break
		}
	}
	if !hit {
		return items, 0
	}
	stripped := 0
	next := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var decoded map[string]any
		if err := decodeOpenAIJSONUseNumber(item, &decoded); err != nil {
			next = append(next, item)
			continue
		}
		encrypted, ok := decoded["encrypted_content"].(string)
		if !ok || encrypted == "" {
			next = append(next, item)
			continue
		}
		if _, matched := invalid[openAIEncryptedContentDigest(encrypted)]; !matched {
			next = append(next, item)
			continue
		}
		nextItem, changed, keep := sanitizeEncryptedReasoningInputItem(decoded)
		if !changed {
			next = append(next, item)
			continue
		}
		stripped++
		if !keep {
			continue
		}
		rebuilt, err := marshalOpenAIUpstreamJSON(nextItem)
		if err != nil {
			next = append(next, item)
			stripped--
			continue
		}
		next = append(next, json.RawMessage(rebuilt))
	}
	if stripped == 0 {
		return items, 0
	}
	return next, stripped
}

// stripOpenAIInvalidEncryptedContentRaw 是 raw JSON 版剥离：先零成本探测，命中
// 才解码改写重编码。返回改写后的 payload 与剥离项数；未命中时原样返回。
func stripOpenAIInvalidEncryptedContentRaw(payload []byte, invalid map[string]struct{}) ([]byte, int, error) {
	if !openAIRawPayloadHasInvalidEncryptedContent(payload, invalid) {
		return payload, 0, nil
	}
	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(payload, &decoded); err != nil {
		return payload, 0, err
	}
	stripped := stripOpenAIInvalidEncryptedContentItems(decoded, invalid)
	if stripped == 0 {
		return payload, 0, nil
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return payload, 0, err
	}
	return rebuilt, stripped, nil
}

// markOpenAIWSInvalidEncryptedContentLineage 把本次被上游拒绝的密文摘要写入
// 会话 lineage。digests 须在剥离前收集。
func (s *OpenAIGatewayService) markOpenAIWSInvalidEncryptedContentLineage(groupID int64, sessionHash string, digests []string) {
	if s == nil || len(digests) == 0 || strings.TrimSpace(sessionHash) == "" {
		return
	}
	stateStore := s.getOpenAIWSStateStore()
	if stateStore == nil {
		return
	}
	stateStore.MarkSessionInvalidEncryptedContent(groupID, sessionHash, digests, s.openAIWSSessionStickyTTL())
}

// sessionInvalidEncryptedContentDigests 返回会话已知失效密文摘要；全局无记录
// 时（常态）零成本返回 nil。
func (s *OpenAIGatewayService) sessionInvalidEncryptedContentDigests(groupID int64, sessionHash string) map[string]struct{} {
	if s == nil || strings.TrimSpace(sessionHash) == "" {
		return nil
	}
	stateStore := s.getOpenAIWSStateStore()
	if stateStore == nil || !stateStore.HasAnySessionInvalidEncryptedContent() {
		return nil
	}
	return stateStore.GetSessionInvalidEncryptedContentDigests(groupID, sessionHash)
}

// openAIWSLineageSessionHashFromContext 取 lineage 会话键：优先 ingress 循环
// 写入的会话哈希（与读取侧同键），否则按请求体派生。
func (s *OpenAIGatewayService) openAIWSLineageSessionHashFromContext(c *gin.Context, body []byte) string {
	if c != nil {
		if fromCtx := strings.TrimSpace(c.GetString(openAIWSIngressSessionHashContextKey)); fromCtx != "" {
			return fromCtx
		}
	}
	return s.GenerateSessionHash(c, body)
}

// markOpenAIWSInvalidEncryptedContentLineageFromPayload 在上游以
// invalid_encrypted_content 拒绝 payload 时记录其密文摘要并输出观测日志。
func (s *OpenAIGatewayService) markOpenAIWSInvalidEncryptedContentLineageFromPayload(
	c *gin.Context,
	payload []byte,
	logKey string,
	accountID int64,
	turn int,
) {
	digests := collectOpenAIEncryptedContentDigestsRaw(payload)
	if len(digests) == 0 {
		return
	}
	s.markOpenAIWSInvalidEncryptedContentLineage(
		getOpenAIGroupIDFromContext(c),
		s.openAIWSLineageSessionHashFromContext(c, payload),
		digests,
	)
	logOpenAIWSModeInfo("%s account_id=%d turn=%d digests=%d", logKey, accountID, turn, len(digests))
}

// stripSessionInvalidEncryptedContentLogged 对 payload 执行会话失效密文剥离并
// 输出观测日志（logKey / logKey+"_skip"），返回（可能已替换的）payload 与剥离
// 项数；未命中或剥离失败时原样返回。
func (s *OpenAIGatewayService) stripSessionInvalidEncryptedContentLogged(
	payload []byte,
	invalid map[string]struct{},
	logKey string,
	accountID int64,
	turn int,
) ([]byte, int) {
	strippedPayload, strippedCount, stripErr := stripOpenAIInvalidEncryptedContentRaw(payload, invalid)
	if stripErr != nil {
		logOpenAIWSModeInfo(
			"%s_skip account_id=%d turn=%d reason=strip_error cause=%s",
			logKey,
			accountID,
			turn,
			truncateOpenAIWSLogValue(stripErr.Error(), openAIWSLogValueMaxLen),
		)
		return payload, 0
	}
	if strippedCount > 0 {
		logOpenAIWSModeInfo(
			"%s account_id=%d turn=%d stripped_items=%d",
			logKey,
			accountID,
			turn,
			strippedCount,
		)
	}
	return strippedPayload, strippedCount
}

// grokInvalidEncryptedContentLineageKey 按 Grok 账号与 API Key 隔离失效密文 lineage，
// 避免在 OpenAI+Grok 混合池中相互污染（OpenAI 可解的密文 Grok 不可解，反之亦然；
// 不同 Grok 账号与不同租户之间的密文配额也彼此隔离）。
func grokInvalidEncryptedContentLineageKey(accountID, apiKeyID int64, sessionHash string) string {
	hash := strings.TrimSpace(sessionHash)
	if accountID <= 0 || hash == "" {
		return ""
	}
	if apiKeyID < 0 {
		apiKeyID = 0
	}
	return fmt.Sprintf("grok:%d:%d:%s", accountID, apiKeyID, hash)
}

func (s *OpenAIGatewayService) grokInvalidEncryptedLineageSessionKey(
	c *gin.Context,
	account *Account,
	ingressBody []byte,
	explicitSessionKey string,
) string {
	if s == nil || account == nil || account.ID <= 0 {
		return ""
	}
	apiKeyID := getAPIKeyIDFromContext(c)
	sessionHash := ""
	if c != nil {
		sessionHash = strings.TrimSpace(c.GetString(openAIWSIngressSessionHashContextKey))
	}
	if sessionHash == "" {
		seed := ""
		if c != nil {
			seed = strings.TrimSpace(c.GetHeader(claudeCodeSessionHeader))
			if seed == "" {
				seed = explicitOpenAIHeaderSessionID(c)
			}
		}
		if seed == "" {
			seed = strings.TrimSpace(explicitSessionKey)
		}
		if seed == "" && len(ingressBody) > 0 {
			if bytes.Contains(ingressBody, []byte(`"metadata"`)) || JSONMayEscapePlainASCII(ingressBody) {
				seed = extractClaudeCodeSessionIDFromPayload(ingressBody)
			}
			if seed == "" && (bytes.Contains(ingressBody, []byte(`"prompt_cache_key"`)) || JSONMayEscapePlainASCII(ingressBody)) {
				seed = strings.TrimSpace(gjson.GetBytes(ingressBody, "prompt_cache_key").String())
			}
		}
		if seed == "" && c != nil {
			seed = strings.TrimSpace(c.GetHeader(grokConversationIDHeader))
		}
		if seed != "" {
			sessionHash, _ = deriveOpenAISessionHashes(seed)
		} else {
			sessionHash = s.GenerateSessionHash(c, ingressBody)
		}
	}
	return grokInvalidEncryptedContentLineageKey(account.ID, apiKeyID, sessionHash)
}

func isEmptyGrokReplayReasoningItem(rawItem any) bool {
	item, ok := rawItem.(map[string]any)
	if !ok || strings.TrimSpace(grokStringValue(item["type"])) != "reasoning" {
		return false
	}
	summary, _ := item["summary"].([]any)
	content, hasContent := item["content"]
	_, hasEncrypted := item["encrypted_content"]
	return !hasEncrypted && len(summary) == 0 && (!hasContent || content == nil)
}

// sanitizeGrokEncryptedReasoningInputItem 复用 OpenAI 密文剥离语义，并在剥离后
// 移除 Grok 转换 compaction/reasoning 留下的空壳 reasoning（无 summary/content），
// 保证首次重试与后续预剥离产生完全一致的请求前缀。
func sanitizeGrokEncryptedReasoningInputItem(item any) (next any, changed bool, keep bool) {
	next, changed, keep = sanitizeEncryptedReasoningInputItem(item)
	if !changed || !keep {
		return next, changed, keep
	}
	if isEmptyGrokReplayReasoningItem(next) {
		return nil, true, false
	}
	return next, true, true
}

func trimGrokEncryptedReasoningItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}
	inputValue, has := reqBody["input"]
	if !has {
		return false
	}
	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := sanitizeGrokEncryptedReasoningInputItem(item)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		nextItem, changed, keep := sanitizeGrokEncryptedReasoningInputItem(input)
		if !changed {
			return false
		}
		if !keep {
			delete(reqBody, "input")
			return true
		}
		nextMap, ok := nextItem.(map[string]any)
		if !ok {
			return false
		}
		reqBody["input"] = nextMap
		return true
	default:
		return false
	}
}

func stripGrokInvalidEncryptedContentItems(reqBody map[string]any, invalid map[string]struct{}) (int, []string) {
	if len(reqBody) == 0 || len(invalid) == 0 {
		return 0, nil
	}
	inputValue, has := reqBody["input"]
	if !has {
		return 0, nil
	}
	stripped := 0
	var matchedDigests []string
	seenMatched := make(map[string]struct{})
	stripItem := func(item any) (next any, changed bool, keep bool) {
		inputItem, ok := item.(map[string]any)
		if !ok {
			return item, false, true
		}
		encrypted, ok := inputItem["encrypted_content"].(string)
		if !ok || encrypted == "" {
			return item, false, true
		}
		digest := openAIEncryptedContentDigest(encrypted)
		if _, hit := invalid[digest]; !hit {
			return item, false, true
		}
		nextItem, itemChanged, keepItem := sanitizeGrokEncryptedReasoningInputItem(item)
		if itemChanged {
			if _, recorded := seenMatched[digest]; !recorded {
				seenMatched[digest] = struct{}{}
				matchedDigests = append(matchedDigests, digest)
			}
		}
		return nextItem, itemChanged, keepItem
	}
	switch input := inputValue.(type) {
	case []any:
		filtered := input[:0]
		for _, item := range input {
			nextItem, changed, keep := stripItem(item)
			if changed {
				stripped++
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if stripped == 0 {
			return 0, nil
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return stripped, matchedDigests
		}
		reqBody["input"] = filtered
		return stripped, matchedDigests
	case map[string]any:
		nextItem, changed, keep := stripItem(input)
		if !changed {
			return 0, nil
		}
		if !keep {
			delete(reqBody, "input")
			return 1, matchedDigests
		}
		nextMap, ok := nextItem.(map[string]any)
		if !ok {
			return 0, nil
		}
		reqBody["input"] = nextMap
		return 1, matchedDigests
	default:
		return 0, nil
	}
}

func stripGrokInvalidEncryptedContentRaw(payload []byte, invalid map[string]struct{}) ([]byte, int, []string, error) {
	if len(payload) == 0 || len(invalid) == 0 ||
		(!bytes.Contains(payload, []byte(`"encrypted_content"`)) && !JSONMayEscapePlainASCII(payload)) {
		return payload, 0, nil, nil
	}
	if !openAIRawPayloadHasInvalidEncryptedContent(payload, invalid) {
		return payload, 0, nil, nil
	}
	var decoded map[string]any
	if err := decodeOpenAIJSONUseNumber(payload, &decoded); err != nil {
		return payload, 0, nil, err
	}
	stripped, matchedDigests := stripGrokInvalidEncryptedContentItems(decoded, invalid)
	if stripped == 0 {
		return payload, 0, nil, nil
	}
	rebuilt, err := marshalOpenAIUpstreamJSON(decoded)
	if err != nil {
		return payload, 0, nil, err
	}
	return rebuilt, stripped, matchedDigests, nil
}

// stripGrokSessionInvalidEncryptedContent 在向 xAI 发送前剥离本 Grok 账号已拒绝过的
// 密文项，并刷新命中会话的 TTL，使长会话（如多小时 Codex 会话）持续保持首轮命中。
func (s *OpenAIGatewayService) stripGrokSessionInvalidEncryptedContent(
	c *gin.Context,
	account *Account,
	ingressBody []byte,
	explicitSessionKey string,
	outboundBody []byte,
) ([]byte, int) {
	if s == nil || account == nil || account.ID <= 0 || len(outboundBody) == 0 {
		return outboundBody, 0
	}
	stateStore := s.getOpenAIWSStateStore()
	if stateStore == nil || !stateStore.HasAnySessionInvalidEncryptedContent() {
		return outboundBody, 0
	}
	lineageKey := s.grokInvalidEncryptedLineageSessionKey(c, account, ingressBody, explicitSessionKey)
	if lineageKey == "" {
		return outboundBody, 0
	}
	groupID := getOpenAIGroupIDFromContext(c)
	invalidDigests := stateStore.GetSessionInvalidEncryptedContentDigests(groupID, lineageKey)
	if len(invalidDigests) == 0 {
		return outboundBody, 0
	}
	strippedBody, strippedCount, matchedDigests, err := stripGrokInvalidEncryptedContentRaw(outboundBody, invalidDigests)
	if err != nil || strippedCount == 0 {
		return outboundBody, 0
	}
	if len(matchedDigests) > 0 {
		stateStore.MarkSessionInvalidEncryptedContent(groupID, lineageKey, matchedDigests, s.openAIWSSessionStickyTTL())
	}
	return strippedBody, strippedCount
}

func (s *OpenAIGatewayService) markGrokInvalidEncryptedContentLineage(
	c *gin.Context,
	account *Account,
	ingressBody []byte,
	explicitSessionKey string,
	digests []string,
) {
	if s == nil || account == nil || account.ID <= 0 || len(digests) == 0 {
		return
	}
	lineageKey := s.grokInvalidEncryptedLineageSessionKey(c, account, ingressBody, explicitSessionKey)
	if lineageKey == "" {
		return
	}
	s.markOpenAIWSInvalidEncryptedContentLineage(getOpenAIGroupIDFromContext(c), lineageKey, digests)
}
