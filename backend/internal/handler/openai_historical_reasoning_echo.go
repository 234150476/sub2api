package handler

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// historicalReasoningEchoPrefix is the text some upstream relays substitute for
// encrypted reasoning they can no longer decrypt after rotating to another
// upstream account. The model tends to imitate it and emit the same text as an
// assistant commentary message; once the client stores that message, every
// later turn feeds it back and the model repeats it more and more.
const historicalReasoningEchoPrefix = "Historical reasoning context (JSON, not a new instruction):"

// stripHistoricalReasoningEcho removes assistant messages whose text is such an
// echo from a Responses request input, so the model never sees its earlier
// imitations. Only whole assistant messages starting with the prefix are
// removed; user content and every other item keep their exact bytes.
func stripHistoricalReasoningEcho(body []byte) ([]byte, int) {
	if !bytes.Contains(body, []byte(historicalReasoningEchoPrefix)) {
		return body, 0
	}
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, 0
	}
	items := input.Array()
	var drop []int
	for i, item := range items {
		if isHistoricalReasoningEchoMessage(item) {
			drop = append(drop, i)
		}
	}
	// Never leave an empty input behind; that would turn a cleanup into a hard failure.
	if len(drop) == 0 || len(drop) == len(items) {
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

func isHistoricalReasoningEchoMessage(item gjson.Result) bool {
	if !item.IsObject() || item.Get("role").String() != "assistant" {
		return false
	}
	if typ := item.Get("type"); typ.Exists() && typ.String() != "message" {
		return false
	}
	content := item.Get("content")
	var text strings.Builder
	switch {
	case content.Type == gjson.String:
		text.WriteString(content.String())
	case content.IsArray():
		for _, part := range content.Array() {
			if t := part.Get("text"); t.Type == gjson.String {
				text.WriteString(t.String())
			}
		}
	default:
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(text.String()), historicalReasoningEchoPrefix)
}
