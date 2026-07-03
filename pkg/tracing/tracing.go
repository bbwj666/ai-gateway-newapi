package tracing

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	ContextTraceIDKey     = "otel_trace_id"
	ContextSpanIDKey      = "otel_span_id"
	ContextTraceparentKey = "traceparent"

	HeaderLangfuseUserID    = "x-langfuse-user-id"
	HeaderLangfuseSessionID = "x-langfuse-session-id"
	HeaderAgentRunID        = "x-agent-run-id"
	HeaderGitLabIssueIID    = "x-gitlab-issue-iid"
	HeaderAgentSkill        = "x-agent-skill"
	HeaderProject           = "x-project"
)

type requestMetadataContextKey struct{}

type RequestMetadata struct {
	UserID         string
	UserIDNumeric  int
	Username       string
	TokenID        int
	TokenName      string
	Group          string
	SessionID      string
	SessionSource  string
	AgentRunID     string
	GitLabIssueIID string
	AgentSkill     string
	Project        string
}

var (
	enabled      bool
	provider     *sdktrace.TracerProvider
	globalTracer trace.Tracer = otel.Tracer("github.com/QuantumNous/new-api/noop")
)

func Init(ctx context.Context) error {
	if !common.GetEnvOrDefaultBool("OTEL_ENABLED", false) {
		return nil
	}

	endpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4318"
	}
	exporterOptions := buildExporterOptions(endpoint)

	exporter, err := otlptracehttp.New(ctx, exporterOptions...)
	if err != nil {
		return fmt.Errorf("create otlp trace exporter: %w", err)
	}

	serviceName := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	if serviceName == "" {
		serviceName = "ai-gateway"
	}
	deploymentEnvironment := strings.TrimSpace(os.Getenv("OTEL_DEPLOYMENT_ENVIRONMENT"))
	if deploymentEnvironment == "" {
		deploymentEnvironment = strings.TrimSpace(os.Getenv("GIN_MODE"))
	}
	if deploymentEnvironment == "" {
		deploymentEnvironment = "local"
	}

	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes("",
		attribute.String("service.name", serviceName),
		attribute.String("deployment.environment", deploymentEnvironment),
	))
	if err != nil {
		return fmt.Errorf("create otel resource: %w", err)
	}

	provider = sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	globalTracer = provider.Tracer("github.com/QuantumNous/new-api/ai-gateway")
	enabled = true
	common.SysLog("OpenTelemetry tracing enabled")
	return nil
}

func Shutdown(ctx context.Context) error {
	if provider == nil {
		return nil
	}
	return provider.Shutdown(ctx)
}

func Enabled() bool {
	return enabled
}

func Tracer() trace.Tracer {
	return globalTracer
}

func ContextTraceFields(ctx context.Context) map[string]interface{} {
	if ctx == nil {
		return nil
	}
	fields := make(map[string]interface{})
	span := trace.SpanFromContext(ctx)
	if span != nil {
		sc := span.SpanContext()
		if sc.IsValid() {
			fields["trace_id"] = sc.TraceID().String()
			fields["span_id"] = sc.SpanID().String()
			if traceparent := Traceparent(span); traceparent != "" {
				fields["traceparent"] = traceparent
			}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

func InjectTraceFields(other map[string]interface{}, ctx context.Context) map[string]interface{} {
	fields := ContextTraceFields(ctx)
	metadata := MetadataFromContext(ctx)
	if len(fields) == 0 && metadata.Empty() {
		return other
	}
	if other == nil {
		other = make(map[string]interface{})
	}
	if len(fields) > 0 {
		other["trace"] = fields
	}
	if !metadata.Empty() {
		other["metadata"] = metadata.Map()
	}
	return other
}

func TraceparentFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	return Traceparent(trace.SpanFromContext(ctx))
}

func Traceparent(span trace.Span) string {
	if span == nil {
		return ""
	}
	sc := span.SpanContext()
	if !sc.IsValid() {
		return ""
	}
	return fmt.Sprintf("00-%s-%s-%02x", sc.TraceID().String(), sc.SpanID().String(), byte(sc.TraceFlags()))
}

func InjectTraceparent(headers map[string]string, span trace.Span) {
	traceparent := Traceparent(span)
	if traceparent == "" {
		return
	}
	if headers != nil {
		headers["traceparent"] = traceparent
	}
}

func StartGenAISpan(ctx context.Context, info *relaycommon.RelayInfo, metadata RequestMetadata) (context.Context, trace.Span) {
	if !Enabled() || info == nil {
		return ctx, trace.SpanFromContext(ctx)
	}
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", relayOperationName(info.RelayMode)),
		attribute.String("gen_ai.request.model", info.OriginModelName),
		attribute.String("gen_ai.system", genAISystem(info.RelayFormat, 0)),
		attribute.Bool("gen_ai.request.stream", info.IsStream),
		attribute.String("ai_gateway.request_id", info.RequestId),
		attribute.String("ai_gateway.relay.format", string(info.RelayFormat)),
		attribute.Int("ai_gateway.relay.mode", info.RelayMode),
		attribute.String("ai_gateway.token.group", info.TokenGroup),
		attribute.Int("ai_gateway.token.id", info.TokenId),
		attribute.Int("ai_gateway.user.id", info.UserId),
		attribute.String("url.path", safeRequestPath(info.RequestURLPath)),
	}
	attrs = append(attrs, metadata.Attributes()...)
	ctx, span := Tracer().Start(ctx, "gen_ai "+relayOperationName(info.RelayMode), trace.WithAttributes(attrs...))
	ctx = ContextWithMetadata(ctx, metadata)
	InjectTraceparent(info.RequestHeaders, span)
	return ctx, span
}

func RequestMetadataFromGin(c *gin.Context, info *relaycommon.RelayInfo) RequestMetadata {
	metadata := RequestMetadata{}
	if c == nil {
		return metadata
	}
	headers := http.Header{}
	if c.Request != nil {
		headers = c.Request.Header
	}

	metadata.AgentRunID = headerValue(headers, HeaderAgentRunID)
	metadata.GitLabIssueIID = headerValue(headers, HeaderGitLabIssueIID)
	metadata.AgentSkill = headerValue(headers, HeaderAgentSkill)
	metadata.Project = headerValue(headers, HeaderProject)

	if info != nil {
		metadata.UserIDNumeric = info.UserId
		metadata.TokenID = info.TokenId
		metadata.Group = firstNonEmpty(info.TokenGroup, info.UsingGroup, info.UserGroup)
	} else {
		metadata.UserIDNumeric = common.GetContextKeyInt(c, constant.ContextKeyUserId)
		metadata.TokenID = common.GetContextKeyInt(c, constant.ContextKeyTokenId)
		metadata.Group = firstNonEmpty(
			common.GetContextKeyString(c, constant.ContextKeyTokenGroup),
			common.GetContextKeyString(c, constant.ContextKeyUsingGroup),
			common.GetContextKeyString(c, constant.ContextKeyUserGroup),
			c.GetString("group"),
		)
	}
	if metadata.TokenID == 0 {
		metadata.TokenID = c.GetInt("token_id")
	}
	metadata.Username = normalizeMetadataValue(c.GetString("username"))
	metadata.TokenName = normalizeMetadataValue(c.GetString("token_name"))

	metadata.UserID = headerValue(headers, HeaderLangfuseUserID)
	if metadata.UserID == "" {
		metadata.UserID = firstNonEmpty(metadata.Username, userIDFallback(metadata.UserIDNumeric))
	}

	metadata.SessionID = headerValue(headers, HeaderLangfuseSessionID)
	if metadata.SessionID != "" {
		metadata.SessionSource = HeaderLangfuseSessionID
	} else if metadata.AgentRunID != "" {
		metadata.SessionID = metadata.AgentRunID
		metadata.SessionSource = HeaderAgentRunID
	} else {
		metadata.SessionID = fallbackSessionID(metadata.UserIDNumeric, metadata.TokenID, requestStartTime(c, info))
		metadata.SessionSource = "fallback_10m_window"
	}

	return metadata
}

func ContextWithMetadata(ctx context.Context, metadata RequestMetadata) context.Context {
	if ctx == nil || metadata.Empty() {
		return ctx
	}
	return context.WithValue(ctx, requestMetadataContextKey{}, metadata)
}

func MetadataFromContext(ctx context.Context) RequestMetadata {
	if ctx == nil {
		return RequestMetadata{}
	}
	metadata, _ := ctx.Value(requestMetadataContextKey{}).(RequestMetadata)
	return metadata
}

func SetSpanMetadata(span trace.Span, metadata RequestMetadata) {
	if span == nil || metadata.Empty() {
		return
	}
	span.SetAttributes(metadata.Attributes()...)
}

func (metadata RequestMetadata) Empty() bool {
	return metadata.UserID == "" &&
		metadata.UserIDNumeric == 0 &&
		metadata.Username == "" &&
		metadata.TokenID == 0 &&
		metadata.TokenName == "" &&
		metadata.Group == "" &&
		metadata.SessionID == "" &&
		metadata.AgentRunID == "" &&
		metadata.GitLabIssueIID == "" &&
		metadata.AgentSkill == "" &&
		metadata.Project == ""
}

func (metadata RequestMetadata) Attributes() []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 20)
	addStringAttr := func(key, value string) {
		if value != "" {
			attrs = append(attrs, attribute.String(key, value))
		}
	}
	addIntAttr := func(key string, value int) {
		if value > 0 {
			attrs = append(attrs, attribute.Int(key, value))
		}
	}

	addStringAttr("user.id", metadata.UserID)
	addStringAttr("langfuse.user.id", metadata.UserID)
	addIntAttr("ai_gateway.user.id", metadata.UserIDNumeric)
	addStringAttr("ai_gateway.user.name", metadata.Username)
	addIntAttr("ai_gateway.token.id", metadata.TokenID)
	addStringAttr("ai_gateway.token.name", metadata.TokenName)
	addStringAttr("ai_gateway.token.group", metadata.Group)
	addStringAttr("session.id", metadata.SessionID)
	addStringAttr("langfuse.session.id", metadata.SessionID)
	addStringAttr("ai_gateway.session.id", metadata.SessionID)
	addStringAttr("ai_gateway.session.source", metadata.SessionSource)
	addStringAttr("ai_gateway.agent.run_id", metadata.AgentRunID)
	addStringAttr("ai_gateway.gitlab.issue_iid", metadata.GitLabIssueIID)
	addStringAttr("ai_gateway.agent.skill", metadata.AgentSkill)
	addStringAttr("ai_gateway.project", metadata.Project)
	return attrs
}

func (metadata RequestMetadata) Map() map[string]interface{} {
	result := make(map[string]interface{})
	addString := func(key, value string) {
		if value != "" {
			result[key] = value
		}
	}
	addInt := func(key string, value int) {
		if value > 0 {
			result[key] = value
		}
	}
	addString("user_id", metadata.UserID)
	addInt("ai_gateway_user_id", metadata.UserIDNumeric)
	addString("username", metadata.Username)
	addInt("token_id", metadata.TokenID)
	addString("token_name", metadata.TokenName)
	addString("group", metadata.Group)
	addString("session_id", metadata.SessionID)
	addString("session_source", metadata.SessionSource)
	addString("agent_run_id", metadata.AgentRunID)
	addString("gitlab_issue_iid", metadata.GitLabIssueIID)
	addString("agent_skill", metadata.AgentSkill)
	addString("project", metadata.Project)
	return result
}

func SetEstimatePromptTokens(ctx context.Context, tokens int) {
	if !Enabled() {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("gen_ai.usage.input_tokens", tokens))
}

func headerValue(headers http.Header, key string) string {
	if headers == nil {
		return ""
	}
	return normalizeMetadataValue(headers.Get(key))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return normalizeMetadataValue(value)
		}
	}
	return ""
}

func userIDFallback(userID int) string {
	if userID <= 0 {
		return ""
	}
	return "user-" + strconv.Itoa(userID)
}

func fallbackSessionID(userID int, tokenID int, start time.Time) string {
	if start.IsZero() {
		start = time.Now()
	}
	windowMinute := (start.Minute() / 10) * 10
	window := time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), windowMinute, 0, 0, start.Location())
	return fmt.Sprintf("user-%d-token-%d-%s", userID, tokenID, window.Format("20060102-1504"))
}

func requestStartTime(c *gin.Context, info *relaycommon.RelayInfo) time.Time {
	if info != nil && !info.StartTime.IsZero() {
		return info.StartTime
	}
	if c == nil {
		return time.Time{}
	}
	return common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
}

func normalizeMetadataValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	var builder strings.Builder
	builder.Grow(len(value))
	for _, r := range value {
		if r >= 32 && r <= 126 {
			builder.WriteRune(r)
		}
	}
	value = builder.String()
	if len(value) <= 200 {
		return value
	}
	for len(value) > 200 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	if len(value) > 200 {
		value = value[:200]
	}
	return value
}

func SetRelayChannel(ctx context.Context, channelID int, channelType int, channelName string, retryIndex int) {
	if !Enabled() {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("ai_gateway.channel.id", channelID),
		attribute.Int("ai_gateway.channel.type", channelType),
		attribute.String("ai_gateway.channel.name", channelName),
		attribute.Int("ai_gateway.retry.index", retryIndex),
		attribute.String("gen_ai.system", genAISystem("", channelType)),
	)
}

func EndGenAISpan(span trace.Span, err *types.NewAPIError) {
	if span == nil {
		return
	}
	if err != nil {
		span.RecordError(err)
		span.SetAttributes(
			attribute.String("error.type", string(err.GetErrorType())),
			attribute.String("error.code", string(err.GetErrorCode())),
			attribute.Int("http.response.status_code", err.StatusCode),
		)
		span.SetStatus(codes.Error, err.Error())
	} else {
		span.SetStatus(codes.Ok, "")
	}
	span.End()
}

func buildExporterOptions(endpoint string) []otlptracehttp.Option {
	options := []otlptracehttp.Option{}
	rawEndpoint := endpoint
	if !strings.Contains(rawEndpoint, "://") {
		options = append(options, otlptracehttp.WithEndpoint(rawEndpoint), otlptracehttp.WithInsecure())
		return options
	}
	parsed, err := url.Parse(rawEndpoint)
	if err != nil || parsed.Host == "" {
		options = append(options, otlptracehttp.WithEndpoint(rawEndpoint), otlptracehttp.WithInsecure())
		return options
	}
	options = append(options, otlptracehttp.WithEndpoint(parsed.Host))
	if parsed.Path != "" && parsed.Path != "/" {
		options = append(options, otlptracehttp.WithURLPath(strings.TrimRight(parsed.Path, "/")))
	}
	if parsed.Scheme != "https" {
		options = append(options, otlptracehttp.WithInsecure())
	}
	return options
}

func safeRequestPath(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if idx := strings.Index(rawURL, "?"); idx >= 0 {
		return rawURL[:idx]
	}
	return rawURL
}

func relayOperationName(relayMode int) string {
	switch relayMode {
	case relayconstant.RelayModeChatCompletions:
		return "chat"
	case relayconstant.RelayModeCompletions:
		return "completion"
	case relayconstant.RelayModeEmbeddings:
		return "embedding"
	case relayconstant.RelayModeModerations:
		return "moderation"
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		return "image"
	case relayconstant.RelayModeAudioSpeech:
		return "speech"
	case relayconstant.RelayModeAudioTranscription:
		return "transcription"
	case relayconstant.RelayModeAudioTranslation:
		return "translation"
	case relayconstant.RelayModeRerank:
		return "rerank"
	case relayconstant.RelayModeResponses, relayconstant.RelayModeResponsesCompact:
		return "responses"
	case relayconstant.RelayModeRealtime:
		return "realtime"
	case relayconstant.RelayModeGemini:
		return "gemini"
	default:
		return "unknown"
	}
}

func genAISystem(format types.RelayFormat, channelType int) string {
	switch channelType {
	case constant.ChannelTypeAnthropic:
		return "anthropic"
	case constant.ChannelTypeGemini:
		return "gemini"
	case constant.ChannelTypeAws:
		return "aws.bedrock"
	case constant.ChannelTypeOpenRouter:
		return "openrouter"
	case constant.ChannelTypeDeepSeek:
		return "deepseek"
	case constant.ChannelTypeXai:
		return "xai"
	}
	switch format {
	case types.RelayFormatClaude:
		return "anthropic"
	case types.RelayFormatGemini:
		return "gemini"
	default:
		return "openai"
	}
}
