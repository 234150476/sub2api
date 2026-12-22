//go:build unit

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

// Real 400 body shape from a relay that rotates upstream accounts (code: null).
const relayHydrationFailedMsg = "The encrypted content for item amsg_01a28f74-49a2-73f2-9c34-ad012017d729 could not be verified. " +
	"Reason: encrypted content hydration failed: Encrypted content could not be decrypted or parsed."

func TestIsOpenAIEncryptedContentRejection(t *testing.T) {
	cases := []struct {
		name, code, msg string
		want            bool
	}{
		{"official code", "invalid_encrypted_content", "anything", true},
		{"relay null code", "", relayHydrationFailedMsg, true},
		{"relay decrypt wording", "", "Encrypted content could not be decrypted", true},
		{"signature invalid full", "thinking_signature_invalid", relayHydrationFailedMsg, true},
		{"signature invalid partial", "thinking_signature_invalid", "The encrypted content could not be verified", false},
		{"other code same text", "context_length_exceeded", relayHydrationFailedMsg, false},
		{"plain bad request", "", "Invalid value for 'input'", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAIEncryptedContentRejection(tc.code, tc.msg))
		})
	}
}

func TestStripOpenAIForeignEncryptedContentItems(t *testing.T) {
	reqBody := map[string]any{"input": []any{
		map[string]any{"type": "message", "role": "user", "content": "hi"},
		map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": "r-cipher", "summary": []any{}},
		map[string]any{"type": "message", "id": "amsg_1", "role": "assistant", "encrypted_content": "m-cipher",
			"content": []any{map[string]any{"type": "output_text", "text": "done"}}},
		map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "shell",
			"arguments": "{}", "encrypted_content": "f-cipher"},
	}}

	require.True(t, stripOpenAIForeignEncryptedContentItems(reqBody))

	input := reqBody["input"].([]any)
	require.Len(t, input, 4)
	reasoning := input[1].(map[string]any)
	require.Equal(t, "r-cipher", reasoning["encrypted_content"], "reasoning is left to the reasoning trimmer")
	msg := input[2].(map[string]any)
	require.NotContains(t, msg, "encrypted_content")
	require.NotContains(t, msg, "id")
	require.Equal(t, "assistant", msg["role"])
	require.NotNil(t, msg["content"])
	call := input[3].(map[string]any)
	require.NotContains(t, call, "encrypted_content")
	require.NotContains(t, call, "id")
	require.Equal(t, "call_1", call["call_id"])
	require.Equal(t, "{}", call["arguments"])

	require.False(t, stripOpenAIForeignEncryptedContentItems(reqBody), "second pass has nothing left to strip")
}

func TestStripOpenAIInvalidEncryptedContentItems_ForeignMessageLineage(t *testing.T) {
	invalid := map[string]struct{}{openAIEncryptedContentDigest("m-cipher"): {}}
	reqBody := map[string]any{"input": []any{
		map[string]any{"type": "message", "id": "amsg_1", "role": "assistant", "encrypted_content": "m-cipher", "content": "a"},
		map[string]any{"type": "message", "id": "amsg_2", "role": "assistant", "encrypted_content": "fresh", "content": "b"},
	}}

	require.Equal(t, 1, stripOpenAIInvalidEncryptedContentItems(reqBody, invalid))

	input := reqBody["input"].([]any)
	require.NotContains(t, input[0].(map[string]any), "encrypted_content")
	require.Equal(t, "fresh", input[1].(map[string]any)["encrypted_content"])
}

// End to end: the relay's null-code 400 triggers one retry that drops the
// encrypted content of assistant messages too, and the retry succeeds.
func TestOpenAIGatewayService_Forward_RetriesRelayHydrationFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	relayErr := `{"error":{"message":"` + relayHydrationFailedMsg + `","type":"upstream_error","param":"","code":null}}`
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(relayErr))},
		{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1,"output_tokens":2}}`))},
	}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	account := &Account{
		ID: 11, Name: "relay-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
	}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", nil)
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)

	body := []byte(`{"model":"gpt-6.3-astra","stream":false,"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},` +
		`{"type":"message","id":"amsg_1","role":"assistant","encrypted_content":"m-cipher","content":[{"type":"output_text","text":"done"}]},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.bodies, 2)
	require.Equal(t, "m-cipher", gjson.GetBytes(upstream.bodies[0], "input.1.encrypted_content").String())
	require.False(t, gjson.GetBytes(upstream.bodies[1], "input.1.encrypted_content").Exists())
	require.False(t, gjson.GetBytes(upstream.bodies[1], "input.1.id").Exists())
	require.Equal(t, "done", gjson.GetBytes(upstream.bodies[1], "input.1.content.0.text").String())
	require.Equal(t, "next", gjson.GetBytes(upstream.bodies[1], "input.2.content.0.text").String())
}
