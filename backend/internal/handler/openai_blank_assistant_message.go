package handler

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Some relays fail a stream midway (e.g. 502 "Upstream service temporarily
// unavailable") after they already emitted an assistant message whose only
// text is whitespace. Codex stores that message as a normal reply and replays
// it on every later turn. Once two of them end the input, some upstreams reject
// the whole request with 400 invalid_prompt, and since the client retries the
// same history (compact included) the conversation stays stuck. The message
// carries no information, so it is removed before forwarding.

// stripBlankAssistantMessages removes assistant messages whose content is empty
// or consists only of whitespace output_text parts from a Responses request
// input. Every other item keeps its exact bytes and order.
func stripBlankAssistantMessages(body []byte) ([]byte, int) {
	if !bytes.Contains(body, []byte(`"assistant"`)) {
		return body, 0
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, 0
	}
	items := input.Array()
	var drop []int
	for i, item := range items {
		if isBlankAssistantMessage(item) {
			drop = append(drop, i)
		}
	}
	return deleteResponsesInputItems(body, len(items), drop)
}

func isBlankAssistantMessage(item gjson.Result) bool {
	if !item.IsObject() || item.Get("type").String() != "message" || item.Get("role").String() != "assistant" {
		return false
	}
	content := item.Get("content")
	switch {
	case !content.Exists() || content.Type == gjson.Null:
		return true
	case content.Type == gjson.String:
		return strings.TrimSpace(content.String()) == ""
	case content.IsArray():
		for _, part := range content.Array() {
			if part.Get("type").String() != "output_text" {
				return false
			}
			text := part.Get("text")
			if text.Exists() && (text.Type != gjson.String || strings.TrimSpace(text.String()) != "") {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// deleteResponsesInputItems deletes the given ascending input indexes. It never
// leaves an empty input behind, since that would turn a cleanup into a hard
// failure; on any problem the original body is returned unchanged.
func deleteResponsesInputItems(body []byte, total int, drop []int) ([]byte, int) {
	if len(drop) == 0 || len(drop) == total {
		return body, 0
	}
	out := body
	for i := len(drop) - 1; i >= 0; i-- {
		next, err := sjson.DeleteBytes(out, "input."+strconv.Itoa(drop[i]))
		if err != nil {
			return body, 0
		}
		out = next
	}
	if !gjson.ValidBytes(out) {
		return body, 0
	}
	return out, len(drop)
}
