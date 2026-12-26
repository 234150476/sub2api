package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const codexDesktopTestUA = "Codex Desktop/0.180.0-alpha.5 (Windows 10.0.26300; x86_64) unknown (Codex Desktop; 0.180.0-alpha.5)"

func TestOpenAIDownstreamKeepaliveFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := map[string]struct {
		ua         string
		originator string
		want       string
	}{
		"codex desktop":     {ua: codexDesktopTestUA, want: openAISSEDataKeepaliveFrame},
		"codex cli":         {ua: "codex_cli_rs/0.179.0 (Windows 10.0.26300; x86_64)", want: openAISSEDataKeepaliveFrame},
		"codex originator":  {ua: "reqwest/0.12", originator: "codex_exec", want: openAISSEDataKeepaliveFrame},
		"generic client":    {ua: "custom-client/1.0", want: openAISSECommentKeepaliveFrame},
		"no user agent set": {want: openAISSECommentKeepaliveFrame},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			if tc.ua != "" {
				c.Request.Header.Set("User-Agent", tc.ua)
			}
			if tc.originator != "" {
				c.Request.Header.Set("originator", tc.originator)
			}
			require.Equal(t, tc.want, openAIDownstreamKeepaliveFrame(c, openAISSECommentKeepaliveFrame))
		})
	}
	require.Equal(t, openAISSECommentKeepaliveFrame, openAIDownstreamKeepaliveFrame(nil, openAISSECommentKeepaliveFrame))
}

// A Codex client waiting for a slow first event must receive data-bearing
// keepalive events (comments do not reset its idle timer), and those bytes must
// still not count as client output so failover stays safe.
func TestStreamingKeepaliveUsesDataEventForCodex(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize: defaultMaxLineSize, StreamDataIntervalTimeout: 2, StreamKeepaliveInterval: 1,
	}}}
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	go func() {
		_, _ = io.WriteString(pw, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"r\"}}\n\n")
	}()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", codexDesktopTestUA)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}
	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "model", "model")
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	body := rec.Body.String()
	require.Contains(t, body, openAISSEDataKeepaliveFrame)
	require.Empty(t, strings.ReplaceAll(body, openAISSEDataKeepaliveFrame, ""), "only keepalive events may precede the failover")
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c), "keepalive bytes must not count as client output")
}

func TestOpenAICompactSSEKeepaliveUsesDataEventForCodex(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, true)
	c.Request.Header.Set("User-Agent", codexDesktopTestUA)
	stop := StartOpenAICompactSSEKeepalive(c, keepaliveTestInterval)
	defer stop()
	waitForKeepaliveBeats()

	require.True(t, StopOpenAICompactSSEKeepaliveCommitted(c))
	body := rec.Body.String()
	require.Contains(t, body, openAISSEDataKeepaliveFrame)
	require.NotContains(t, body, ": keepalive\n\n")
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c), "keepalive bytes must not count as semantic output")
}
