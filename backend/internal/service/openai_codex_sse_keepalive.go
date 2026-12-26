package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
)

// Codex reads Responses SSE through eventsource-stream, which drops comment
// lines and data-less events before they surface, and it wraps every
// stream.next() in timeout(stream_idle_timeout_ms) (codex-rs
// codex-api/src/sse/responses.rs). A comment keepalive therefore never resets
// that timer. When the upstream takes longer than the timeout to send its first
// event (remote compaction on some relays answers only after ~90s while users
// commonly set 60s), Codex aborts with "idle timeout waiting for SSE" and
// retries, paying for the whole compaction again each time.
//
// Codex clients get a data-bearing keepalive event instead. It has the same
// shape as OpenAI's own keepalive events; Codex parses it and ignores it, but
// the received event restarts the idle timer. Other clients keep the comment.
const (
	openAISSECommentKeepaliveFrame = ":\n\n"
	openAISSEDataKeepaliveFrame    = "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n"
)

// downstreamIsCodexClient reports whether the downstream request comes from an
// official Codex client (CLI, Desktop, exec, SDK).
func downstreamIsCodexClient(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	return openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
}

// openAIDownstreamKeepaliveFrame picks the keepalive bytes for this downstream:
// a data event for Codex, otherwise the caller's existing comment frame.
func openAIDownstreamKeepaliveFrame(c *gin.Context, commentFrame string) string {
	if downstreamIsCodexClient(c) {
		return openAISSEDataKeepaliveFrame
	}
	return commentFrame
}
