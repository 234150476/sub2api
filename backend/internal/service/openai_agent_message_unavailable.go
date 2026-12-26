package service

import (
	"errors"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
)

// Some relays (seen on BearLab, 2026-12) cannot decrypt an encrypted
// agent_message (a subagent report produced under another upstream account).
// Instead of an HTTP error they fabricate a 200 SSE stream within ~1ms and with
// zero usage: one assistant message whose only text is
// "input[N]: 智能体任务正文缺失，本轮未执行。请提供原始任务文本。", then
// response.incomplete {reason: agent_task_unavailable}. The model never runs and
// Codex stops the turn until the user intervenes.
//
// N is the newest encrypted agent_message; replacing only that one makes the
// relay flag the previous one, so recovery replaces the encrypted part of every
// agent_message with a plain-text note and replays once on the same account
// (verified against the relay: the rewritten request completes normally).
// Codex resends its stored history every turn, so the rewrite repeats per turn
// at the cost of one instant, zero-usage fake response.

var openAIAgentTaskUnavailableTextPattern = regexp.MustCompile(`^\s*input\[\d+\]\s*[:：]\s*智能体任务正文缺失`)

const openAIAgentTaskUnavailableReason = "agent_task_unavailable"

// The note is read again on every later turn, so it must not push the model to
// re-dispatch work that later turns already covered.
const openAIAgentMessageUnavailableNote = "[这条子代理消息因上游切换无法读取，内容已丢失。" +
	"如果后面的对话已经用到了这条结果，忽略即可；否则用 list_agents 查看该子代理状态，" +
	"需要时重新派发或自己重做这一步，不要询问用户。]"

type openAIAgentTaskUnavailableSignal struct {
	payload []byte
	message string
}

func (e *openAIAgentTaskUnavailableSignal) Error() string {
	return "upstream agent task unavailable: " + e.message
}

func asOpenAIAgentTaskUnavailableSignal(err error) (*openAIAgentTaskUnavailableSignal, bool) {
	var signal *openAIAgentTaskUnavailableSignal
	return signal, errors.As(err, &signal) && signal != nil
}

// newOpenAIAgentTaskUnavailableSignal returns a signal when a stream event is
// the relay's fabricated "agent task unavailable" answer, otherwise nil.
func newOpenAIAgentTaskUnavailableSignal(eventType string, data []byte) error {
	var text string
	switch strings.TrimSpace(eventType) {
	case "response.output_text.delta":
		text = gjson.GetBytes(data, "delta").String()
	case "response.output_text.done":
		text = gjson.GetBytes(data, "text").String()
	case "response.incomplete":
		reason := gjson.GetBytes(data, "response.incomplete_details.reason").String()
		if strings.TrimSpace(reason) != openAIAgentTaskUnavailableReason {
			return nil
		}
		text = reason
	default:
		return nil
	}
	if text != openAIAgentTaskUnavailableReason && !openAIAgentTaskUnavailableTextPattern.MatchString(text) {
		return nil
	}
	return &openAIAgentTaskUnavailableSignal{
		payload: append([]byte(nil), data...),
		message: sanitizeUpstreamErrorMessage(strings.TrimSpace(text)),
	}
}

// replaceOpenAIEncryptedAgentMessageParts swaps every encrypted_content part of
// agent_message input items for a plain-text note and returns how many parts
// changed. Visible text parts and all other items are left untouched.
func replaceOpenAIEncryptedAgentMessageParts(reqBody map[string]any) int {
	input, ok := reqBody["input"].([]any)
	if !ok {
		return 0
	}
	replaced := 0
	for _, rawItem := range input {
		item, ok := rawItem.(map[string]any)
		if !ok || item["type"] != "agent_message" {
			continue
		}
		parts, ok := item["content"].([]any)
		if !ok {
			continue
		}
		for i, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok || part["type"] != "encrypted_content" {
				continue
			}
			parts[i] = map[string]any{"type": "input_text", "text": openAIAgentMessageUnavailableNote}
			replaced++
		}
	}
	return replaced
}
