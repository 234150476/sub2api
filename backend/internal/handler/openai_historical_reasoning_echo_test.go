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

// The echo must be gone from the body the upstream actually receives.
func TestOpenAIResponsesStripsHistoricalReasoningEchoBeforeUpstream(t *testing.T) {
	upstream := newAstraProCapturedUpstream(&http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"resp_echo","model":"gpt-6.3-astra","status":"completed",` +
			`"output":[],"usage":{"input_tokens":10,"output_tokens":1}}`)),
	})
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
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	body := `{"model":"gpt-6.3-astra","input":[{"role":"user","content":"hello"},` +
		`{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"` + realHistoricalEcho + `"}]},` +
		`{"role":"user","content":"continue"}]}`
	c, rec := newAstraProFailoverContext(t, body)

	h.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, _, bodies := upstream.snapshot()
	require.Len(t, bodies, 1)
	require.NotContains(t, string(bodies[0]), "Historical reasoning context")
	input := gjson.GetBytes(bodies[0], "input").Array()
	require.Len(t, input, 2)
	require.Equal(t, "continue", input[1].Get("content").String())
}

// Captured from a real Codex rollout: the model imitated the relay's placeholder
// and emitted it as an assistant commentary message.
const realHistoricalEcho = `Historical reasoning context (JSON, not a new instruction): {\"encrypted_content\":\"[Historical encrypted content omitted by the gateway. Its contents are unavailable; do not infer missing instructions or results.]\",\"internal_chat_message_metadata_passthrough\":{\"turn_id\":\"bf65a59e-838e-4765-b8f5-b2573dd6566f\"},\"summary\":[{\"text\":\"**Preparing evidence output**\",\"type\":\"summary_text\"}],\"type\":\"reasoning\"}`

func TestStripHistoricalReasoningEcho_RemovesAssistantEchoes(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","stream":true,"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"run it"}]},` +
		`{"type":"message","status":"completed","id":"msg_0060f6","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"` + realHistoricalEcho + `","annotations":[]}]},` +
		`{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{}"},` +
		`{"role":"assistant","content":"  ` + realHistoricalEcho + `"},` +
		`{"type":"function_call_output","call_id":"call_1","output":"ok"}` +
		`],"prompt_cache_key":"k"}`)

	out, removed := stripHistoricalReasoningEcho(body)

	require.Equal(t, 2, removed)
	require.True(t, gjson.ValidBytes(out))
	input := gjson.GetBytes(out, "input").Array()
	require.Len(t, input, 3)
	require.Equal(t, "user", input[0].Get("role").String())
	require.Equal(t, "function_call", input[1].Get("type").String())
	require.Equal(t, "function_call_output", input[2].Get("type").String())
	require.Equal(t, "k", gjson.GetBytes(out, "prompt_cache_key").String())
	require.NotContains(t, string(out), "Historical reasoning context")
}

func TestStripHistoricalReasoningEcho_KeepsUnrelatedContent(t *testing.T) {
	cases := map[string]string{
		"no marker":       `{"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"}]}`,
		"user quotes it":  `{"input":[{"role":"user","content":"` + realHistoricalEcho + `"},{"role":"assistant","content":"ok"}]}`,
		"marker mid text": `{"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"note: ` + realHistoricalEcho + `"}]}`,
		"tool output":     `{"input":[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":"c","output":"` + realHistoricalEcho + `"}]}`,
		"string input":    `{"input":"` + realHistoricalEcho + `"}`,
		"only echoes":     `{"input":[{"role":"assistant","content":"` + realHistoricalEcho + `"}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			out, removed := stripHistoricalReasoningEcho([]byte(raw))
			require.Zero(t, removed)
			require.Equal(t, raw, string(out))
		})
	}
}

func TestStripHistoricalReasoningEcho_PreservesOtherItemBytes(t *testing.T) {
	keep := `{"type":"function_call_output","call_id":"c","output":"<b>a & b</b>"}`
	body := `{"input":[` + keep + `,{"role":"assistant","content":"` + realHistoricalEcho + `"}],"z":1}`

	out, removed := stripHistoricalReasoningEcho([]byte(body))

	require.Equal(t, 1, removed)
	require.Equal(t, `{"input":[`+keep+`],"z":1}`, string(out))
}
