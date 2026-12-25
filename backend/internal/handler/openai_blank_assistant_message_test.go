//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Shape captured from a real Codex rollout: a relay emitted this message right
// before failing the stream with 502, and Codex stored it as a normal reply.
const blankRelayAssistantItem = `{"type":"message","status":"completed","id":"msg_ft_74381e635ec19ba3b472be3b5e30a259","role":"assistant",` +
	`"content":[{"type":"output_text","text":" ","annotations":[]}],` +
	`"internal_chat_message_metadata_passthrough":{"turn_id":"t1","content_item_kinds":["unknown"]}}`

const blankTestUser = `{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}`

func TestStripBlankAssistantMessages_TrailingPairRemoved(t *testing.T) {
	body := `{"model":"gpt-5","input":[` + blankTestUser + `,` + blankRelayAssistantItem + `,` + blankRelayAssistantItem + `],"stream":true}`

	out, removed := stripBlankAssistantMessages([]byte(body))

	require.Equal(t, 2, removed)
	require.Equal(t, `{"model":"gpt-5","input":[`+blankTestUser+`],"stream":true}`, string(out))
}

func TestStripBlankAssistantMessages_MiddleAndNewlineRemoved(t *testing.T) {
	newline := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"\n  "}]}`
	empty := `{"type":"message","role":"assistant","content":[]}`
	body := `{"input":[` + blankTestUser + `,` + newline + `,` + empty + `,` + blankTestUser + `]}`

	out, removed := stripBlankAssistantMessages([]byte(body))

	require.Equal(t, 2, removed)
	require.Equal(t, `{"input":[`+blankTestUser+`,`+blankTestUser+`]}`, string(out))
}

func TestStripBlankAssistantMessages_KeepsEverythingElse(t *testing.T) {
	cases := map[string]string{
		"normal reply":    `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`,
		"blank + text":    `{"type":"message","role":"assistant","content":[{"type":"output_text","text":" "},{"type":"output_text","text":"hi"}]}`,
		"refusal":         `{"type":"message","role":"assistant","content":[{"type":"refusal","refusal":"no"}]}`,
		"blank + refusal": `{"type":"message","role":"assistant","content":[{"type":"output_text","text":" "},{"type":"refusal","refusal":""}]}`,
		"blank user":      `{"type":"message","role":"user","content":[{"type":"input_text","text":" "}]}`,
		"blank developer": `{"type":"message","role":"developer","content":[{"type":"input_text","text":" "}]}`,
		"reasoning":       `{"type":"reasoning","summary":[],"encrypted_content":"gAAAAA"}`,
		"compaction":      `{"type":"compaction","encrypted_content":"x"}`,
		"tool call":       `{"type":"custom_tool_call","call_id":"c","name":"apply_patch","input":" "}`,
		"no type":         `{"role":"assistant","content":" "}`,
	}
	for name, item := range cases {
		t.Run(name, func(t *testing.T) {
			raw := `{"input":[` + blankTestUser + `,` + item + `]}`
			out, removed := stripBlankAssistantMessages([]byte(raw))
			require.Zero(t, removed)
			require.Equal(t, raw, string(out))
		})
	}
}

func TestStripBlankAssistantMessages_NeverEmptiesInput(t *testing.T) {
	raw := `{"input":[` + blankRelayAssistantItem + `]}`
	out, removed := stripBlankAssistantMessages([]byte(raw))
	require.Zero(t, removed)
	require.Equal(t, raw, string(out))
}

func TestOpenAIResponsesStripsBlankAssistantMessagesBeforeUpstream(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/responses/compact"} {
		t.Run(path, func(t *testing.T) {
			upstream := newAstraProCapturedUpstream(&http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"id":"resp_blank","model":"gpt-6.3-astra","status":"completed",` +
					`"output":[],"usage":{"input_tokens":10,"output_tokens":1}}`)),
			})
			h := newBlankStripTestHandler(t, upstream)
			body := `{"model":"gpt-6.3-astra","input":[` + blankTestUser + `,` + blankRelayAssistantItem + `,` + blankRelayAssistantItem + `]}`
			c, rec := newAstraProFailoverContext(t, body)
			c.Request.URL.Path = path

			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			_, _, bodies := upstream.snapshot()
			require.Len(t, bodies, 1)
			require.NotContains(t, string(bodies[0]), "msg_ft_")
			input := gjson.GetBytes(bodies[0], "input").Array()
			require.Len(t, input, 1)
			require.Equal(t, "user", input[0].Get("role").String())
		})
	}
}

func newBlankStripTestHandler(t *testing.T, upstream service.HTTPUpstream) *OpenAIGatewayHandler {
	t.Helper()
	account := service.Account{
		ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test-key"},
	}
	usageRepo := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSUsageHandlerAccountRepoStub{account: account}, usageRepo, nil, nil, nil, nil, nil, cfg,
		nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	return NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
}
