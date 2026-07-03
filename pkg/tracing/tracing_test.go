package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

func TestRequestMetadataFromGinUsesExplicitHeaders(t *testing.T) {
	t.Parallel()

	ctx := newMetadataTestContext(t)
	ctx.Request.Header.Set(HeaderLangfuseUserID, "wchw")
	ctx.Request.Header.Set(HeaderLangfuseSessionID, "session-001")
	ctx.Request.Header.Set(HeaderAgentRunID, "run-001")
	ctx.Request.Header.Set(HeaderGitLabIssueIID, "74")
	ctx.Request.Header.Set(HeaderAgentSkill, "feature")
	ctx.Request.Header.Set(HeaderProject, "ai-gateway")
	ctx.Set("username", "ignored-user")
	ctx.Set("token_name", "codex-key")

	metadata := RequestMetadataFromGin(ctx, &relaycommon.RelayInfo{
		UserId:     123,
		TokenId:    8,
		TokenGroup: "default",
		StartTime:  time.Date(2026, 6, 17, 11, 35, 10, 0, time.Local),
	})

	require.Equal(t, "wchw", metadata.UserID)
	require.Equal(t, "session-001", metadata.SessionID)
	require.Equal(t, HeaderLangfuseSessionID, metadata.SessionSource)
	require.Equal(t, "run-001", metadata.AgentRunID)
	require.Equal(t, "74", metadata.GitLabIssueIID)
	require.Equal(t, "feature", metadata.AgentSkill)
	require.Equal(t, "ai-gateway", metadata.Project)
	require.Equal(t, 123, metadata.UserIDNumeric)
	require.Equal(t, 8, metadata.TokenID)
	require.Equal(t, "codex-key", metadata.TokenName)
	require.Equal(t, "default", metadata.Group)
}

func TestRequestMetadataFromGinFallsBackToRunIDSession(t *testing.T) {
	t.Parallel()

	ctx := newMetadataTestContext(t)
	ctx.Request.Header.Set(HeaderAgentRunID, "run-abc")
	ctx.Set("username", "wchw")

	metadata := RequestMetadataFromGin(ctx, &relaycommon.RelayInfo{
		UserId:     123,
		TokenId:    8,
		TokenGroup: "default",
		StartTime:  time.Date(2026, 6, 17, 11, 35, 10, 0, time.Local),
	})

	require.Equal(t, "wchw", metadata.UserID)
	require.Equal(t, "run-abc", metadata.SessionID)
	require.Equal(t, HeaderAgentRunID, metadata.SessionSource)
}

func TestRequestMetadataFromGinFallsBackToTenMinuteWindowSession(t *testing.T) {
	t.Parallel()

	ctx := newMetadataTestContext(t)
	common.SetContextKey(ctx, constant.ContextKeyRequestStartTime, time.Date(2026, 6, 17, 11, 35, 10, 0, time.Local))
	ctx.Set("username", "")

	metadata := RequestMetadataFromGin(ctx, &relaycommon.RelayInfo{
		UserId:     123,
		TokenId:    8,
		TokenGroup: "default",
	})

	require.Equal(t, "user-123", metadata.UserID)
	require.Equal(t, "user-123-token-8-20260617-1130", metadata.SessionID)
	require.Equal(t, "fallback_10m_window", metadata.SessionSource)
}

func TestInjectTraceFieldsIncludesMetadata(t *testing.T) {
	t.Parallel()

	traceID, err := trace.TraceIDFromHex("11111111111111111111111111111111")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("2222222222222222")
	require.NoError(t, err)
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     spanID,
		TraceFlags: trace.FlagsSampled,
	})
	ctx := trace.ContextWithSpanContext(context.Background(), spanContext)
	ctx = ContextWithMetadata(ctx, RequestMetadata{
		UserID:         "wchw",
		UserIDNumeric:  123,
		Username:       "wchw",
		TokenID:        8,
		TokenName:      "codex-key",
		Group:          "default",
		SessionID:      "session-001",
		SessionSource:  HeaderLangfuseSessionID,
		AgentRunID:     "run-001",
		GitLabIssueIID: "74",
		AgentSkill:     "feature",
		Project:        "ai-gateway",
	})

	other := InjectTraceFields(nil, ctx)

	traceFields, ok := other["trace"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "11111111111111111111111111111111", traceFields["trace_id"])
	require.Equal(t, "2222222222222222", traceFields["span_id"])
	metadata, ok := other["metadata"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, "wchw", metadata["user_id"])
	require.Equal(t, "session-001", metadata["session_id"])
	require.Equal(t, "run-001", metadata["agent_run_id"])
	require.Equal(t, "74", metadata["gitlab_issue_iid"])
}

func newMetadataTestContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	return ctx
}
