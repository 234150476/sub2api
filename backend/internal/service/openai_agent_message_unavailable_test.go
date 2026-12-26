package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const agentTaskUnavailableText = "input[503]: 智能体任务正文缺失，本轮未执行。请提供原始任务文本。"

// Captured from BearLab (2026-12-26): the whole fabricated stream arrives
// within ~1ms of the headers with zero usage.
const agentTaskUnavailableFakeStream = "event: response.created\n" +
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"01a2b1c1-f394-7403-beaf-00b840ca4b09","object":"response","status":"in_progress","model":"gpt-6.3-astra","output":[]}}` + "\n\n" +
	"event: response.in_progress\n" +
	`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"01a2b1c1-f394-7403-beaf-00b840ca4b09","object":"response","status":"in_progress","model":"gpt-6.3-astra","output":[]}}` + "\n\n" +
	"event: response.output_item.added\n" +
	`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"content":[],"id":"msg_01a2b1c1","role":"assistant","status":"in_progress","type":"message"}}` + "\n\n" +
	"event: response.content_part.added\n" +
	`data: {"type":"response.content_part.added","sequence_number":3,"content_index":0,"item_id":"msg_01a2b1c1","output_index":0,"part":{"annotations":[],"text":"","type":"output_text"}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","sequence_number":4,"content_index":0,"item_id":"msg_01a2b1c1","output_index":0,"delta":"` + agentTaskUnavailableText + `"}` + "\n\n" +
	"event: response.output_text.done\n" +
	`data: {"type":"response.output_text.done","sequence_number":5,"content_index":0,"item_id":"msg_01a2b1c1","output_index":0,"text":"` + agentTaskUnavailableText + `"}` + "\n\n" +
	"event: response.incomplete\n" +
	`data: {"type":"response.incomplete","sequence_number":8,"response":{"id":"01a2b1c1-f394-7403-beaf-00b840ca4b09","object":"response","status":"incomplete","model":"gpt-6.3-astra","incomplete_details":{"reason":"agent_task_unavailable"},"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}}` + "\n\n"

const agentTaskOKStream = "event: response.created\n" +
	`data: {"type":"response.created","response":{"id":"resp_ok","object":"response","status":"in_progress","model":"gpt-6.3-astra","output":[]}}` + "\n\n" +
	"event: response.output_text.delta\n" +
	`data: {"type":"response.output_text.delta","item_id":"msg_ok","output_index":0,"content_index":0,"delta":"继续干活"}` + "\n\n" +
	"event: response.completed\n" +
	`data: {"type":"response.completed","response":{"id":"resp_ok","object":"response","status":"completed","model":"gpt-6.3-astra","output":[{"type":"message","id":"msg_ok","role":"assistant","content":[{"type":"output_text","text":"继续干活"}]}],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}` + "\n\n"

// One encrypted subagent report, one plain one, plus unrelated items.
const agentTaskRequestBody = `{"model":"gpt-6.3-astra","stream":true,"input":[` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
	`{"type":"agent_message","id":"amsg_enc","author":"/root/a","recipient":"/root","content":[{"type":"input_text","text":"Message Type: MESSAGE\nPayload:\n"},{"type":"encrypted_content","encrypted_content":"gAAAAenc"}]},` +
	`{"type":"agent_message","id":"amsg_plain","author":"/root/a","recipient":"/root","content":[{"type":"input_text","text":"Payload:\nok"}]},` +
	`{"type":"reasoning","encrypted_content":"gAAAAreason","summary":[]}]}`

func TestNewOpenAIAgentTaskUnavailableSignal(t *testing.T) {
	cases := []struct {
		name      string
		eventType string
		data      string
		hit       bool
	}{
		{"fake delta", "response.output_text.delta", `{"delta":"` + agentTaskUnavailableText + `"}`, true},
		{"fake done", "response.output_text.done", `{"text":"` + agentTaskUnavailableText + `"}`, true},
		{"incomplete reason", "response.incomplete", `{"response":{"incomplete_details":{"reason":"agent_task_unavailable"}}}`, true},
		{"other incomplete reason", "response.incomplete", `{"response":{"incomplete_details":{"reason":"max_output_tokens"}}}`, false},
		{"normal text", "response.output_text.delta", `{"delta":"hello"}`, false},
		{"text mentioning input index", "response.output_text.delta", `{"delta":"input[3]: 这一项没问题"}`, false},
		{"phrase not at start", "response.output_text.delta", `{"delta":"他说 input[1]: 智能体任务正文缺失"}`, false},
		{"unrelated event", "response.created", `{"delta":"` + agentTaskUnavailableText + `"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := newOpenAIAgentTaskUnavailableSignal(tc.eventType, []byte(tc.data))
			_, ok := asOpenAIAgentTaskUnavailableSignal(err)
			require.Equal(t, tc.hit, ok)
		})
	}
}

func TestReplaceOpenAIEncryptedAgentMessageParts(t *testing.T) {
	decoded := newOpenAIRequestView([]byte(agentTaskRequestBody))
	reqBody, err := decoded.Decode(nil)
	require.NoError(t, err)

	require.Equal(t, 1, replaceOpenAIEncryptedAgentMessageParts(reqBody))
	out, err := marshalOpenAIUpstreamJSON(reqBody)
	require.NoError(t, err)

	require.Equal(t, "Message Type: MESSAGE\nPayload:\n", gjson.GetBytes(out, "input.1.content.0.text").String())
	require.Equal(t, "input_text", gjson.GetBytes(out, "input.1.content.1.type").String())
	require.Equal(t, openAIAgentMessageUnavailableNote, gjson.GetBytes(out, "input.1.content.1.text").String())
	require.False(t, strings.Contains(string(out), "gAAAAenc"))
	require.Equal(t, "amsg_enc", gjson.GetBytes(out, "input.1.id").String())
	require.Equal(t, "Payload:\nok", gjson.GetBytes(out, "input.2.content.0.text").String())
	require.Equal(t, "gAAAAreason", gjson.GetBytes(out, "input.3.encrypted_content").String(), "reasoning items are not touched")
	require.Equal(t, 0, replaceOpenAIEncryptedAgentMessageParts(reqBody), "a second pass has nothing left to replace")
}

func newAgentTaskTestForward(t *testing.T, streams ...string) (*OpenAIGatewayService, *httpUpstreamSequenceRecorder, *Account) {
	t.Helper()
	upstream := &httpUpstreamSequenceRecorder{}
	for _, s := range streams {
		upstream.responses = append(upstream.responses, &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(s)),
		})
	}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 235, Name: "bear-test", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "http://relay.invalid/v1"},
	}
	return svc, upstream, account
}

func newAgentTaskTestContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", codexDesktopTestUA)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return c, rec
}

func TestForwardRetriesRelayAgentTaskUnavailableOnce(t *testing.T) {
	svc, upstream, account := newAgentTaskTestForward(t, agentTaskUnavailableFakeStream, agentTaskOKStream)
	c, rec := newAgentTaskTestContext()

	result, err := svc.Forward(context.Background(), c, account, []byte(agentTaskRequestBody))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, upstream.callCount)

	first, second := upstream.bodies[0], upstream.bodies[1]
	require.Equal(t, "gAAAAenc", gjson.GetBytes(first, "input.1.content.1.encrypted_content").String(), "first attempt is sent unchanged")
	require.Equal(t, openAIAgentMessageUnavailableNote, gjson.GetBytes(second, "input.1.content.1.text").String())
	require.NotContains(t, string(second), "gAAAAenc")

	body := rec.Body.String()
	require.Contains(t, body, "继续干活")
	require.NotContains(t, body, "智能体任务正文缺失", "the fabricated answer must never reach the client")
	require.NotContains(t, body, "agent_task_unavailable")
}

func TestForwardAgentTaskUnavailableWithoutAgentMessagesFailsOver(t *testing.T) {
	svc, upstream, account := newAgentTaskTestForward(t, agentTaskUnavailableFakeStream)
	c, rec := newAgentTaskTestContext()
	plain := `{"model":"gpt-6.3-astra","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`

	_, err := svc.Forward(context.Background(), c, account, []byte(plain))
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, 1, upstream.callCount, "nothing to rewrite, so no same-account replay")
	require.NotContains(t, rec.Body.String(), "智能体任务正文缺失")
}

func TestForwardAgentTaskUnavailableRetriesOnlyOnce(t *testing.T) {
	svc, upstream, account := newAgentTaskTestForward(t, agentTaskUnavailableFakeStream, agentTaskUnavailableFakeStream)
	c, rec := newAgentTaskTestContext()

	_, err := svc.Forward(context.Background(), c, account, []byte(agentTaskRequestBody))
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, 2, upstream.callCount, "one rewrite-and-replay, then fail over")
	require.NotContains(t, rec.Body.String(), "智能体任务正文缺失")
}
