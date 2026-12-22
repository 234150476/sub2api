package service

import (
	"strings"
)

// Some relays rotate requests across upstream accounts and bind encrypted
// content to the account that produced it, not only on reasoning items but
// also on assistant messages and tool calls (e.g. "amsg_*" items). When the
// next turn lands on another account they reject the replay with a 400 whose
// error code is null and only the message says the content "could not be
// verified". These helpers widen the existing invalid_encrypted_content
// recovery to that shape. They are only used after such a rejection, so a
// normal request never loses its encrypted context.

// isOpenAIEncryptedContentRejection reports whether a 400 upstream error says
// the replayed encrypted content cannot be used by the serving account.
func isOpenAIEncryptedContentRejection(upstreamCode, upstreamMsg string) bool {
	code := strings.ToLower(strings.TrimSpace(upstreamCode))
	msg := strings.ToLower(upstreamMsg)
	mentionsUnverifiable := strings.Contains(msg, "encrypted content") &&
		(strings.Contains(msg, "could not be verified") || strings.Contains(msg, "could not be decrypted"))
	switch code {
	case "invalid_encrypted_content":
		return true
	case "thinking_signature_invalid":
		return mentionsUnverifiable && strings.Contains(msg, "could not be decrypted or parsed")
	case "":
		return mentionsUnverifiable
	default:
		return false
	}
}

// isOpenAIReasoningLikeItemType lists the item types the original reasoning
// sanitizer owns; everything else is handled by the foreign-item sanitizer.
func isOpenAIReasoningLikeItemType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "reasoning", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

// sanitizeOpenAIEncryptedContentInputItem strips account-bound encrypted
// content from any input item. Reasoning-like items keep the original
// semantics; other items lose encrypted_content and their server-issued id,
// while their visible content, call_id and arguments are kept.
func sanitizeOpenAIEncryptedContentInputItem(item any) (next any, changed bool, keep bool) {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return item, false, true
	}
	itemType, _ := inputItem["type"].(string)
	if isOpenAIReasoningLikeItemType(itemType) {
		return sanitizeEncryptedReasoningInputItem(item)
	}
	if _, has := inputItem["encrypted_content"]; !has {
		return item, false, true
	}
	delete(inputItem, "encrypted_content")
	delete(inputItem, "id")
	return inputItem, true, true
}

// stripOpenAIForeignEncryptedContentItems applies the foreign-item sanitizer to
// non-reasoning input items and reports whether anything changed. Reasoning
// items are left to trimOpenAIEncryptedReasoningItems.
func stripOpenAIForeignEncryptedContentItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}
	changed := false
	visit := func(item any) {
		inputItem, ok := item.(map[string]any)
		if !ok {
			return
		}
		if itemType, _ := inputItem["type"].(string); isOpenAIReasoningLikeItemType(itemType) {
			return
		}
		if _, did, _ := sanitizeOpenAIEncryptedContentInputItem(inputItem); did {
			changed = true
		}
	}
	switch input := reqBody["input"].(type) {
	case []any:
		for _, item := range input {
			visit(item)
		}
	case []map[string]any:
		for _, item := range input {
			visit(item)
		}
	case map[string]any:
		visit(input)
	}
	return changed
}
