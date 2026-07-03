package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type config struct {
	otelEndpoint string
	gatewayURL   string
	model        string
	apiKey       string
	runID        string
	issueIID     string
	project      string
	skill        string
}

type chatResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

func main() {
	ctx := context.Background()
	cfg := parseConfig()
	if err := validateConfig(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "agent_tracing_demo_error=%v\n", err)
		os.Exit(2)
	}

	shutdown, err := initTracing(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "agent_tracing_demo_error=%v\n", err)
		os.Exit(2)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(os.Stderr, "agent_tracing_demo_shutdown_error=%v\n", err)
		}
	}()

	tracer := otel.Tracer("github.com/QuantumNous/new-api/scripts/agent_tracing_demo")
	ctx, runSpan := tracer.Start(ctx, "agent.run.demo", trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(
		attribute.String("agent.run_id", cfg.runID),
		attribute.String("agent.skill", cfg.skill),
		attribute.String("gitlab.project", cfg.project),
		attribute.String("gitlab.issue_iid", cfg.issueIID),
		attribute.String("deployment.environment", "local"),
	))
	runTraceID := runSpan.SpanContext().TraceID().String()
	fmt.Printf("agent_run_id=%s\n", cfg.runID)
	fmt.Printf("agent_trace_id=%s\n", runTraceID)
	fmt.Printf("otel_endpoint=%s\n", cfg.otelEndpoint)
	fmt.Printf("gateway_url=%s\n", cfg.gatewayURL)
	fmt.Printf("model=%s\n", cfg.model)

	err = runDemo(ctx, tracer, cfg)
	if err != nil {
		runSpan.RecordError(err)
		runSpan.SetStatus(codes.Error, err.Error())
	} else {
		runSpan.SetStatus(codes.Ok, "")
	}
	runSpan.End()

	if err != nil {
		fmt.Fprintf(os.Stderr, "agent_tracing_demo_error=%v\n", err)
		os.Exit(1)
	}
	fmt.Println("agent_tracing_demo_status=ok")
}

func parseConfig() config {
	cfg := config{}
	flag.StringVar(&cfg.otelEndpoint, "otel-endpoint", envDefault("OTEL_EXPORTER_OTLP_ENDPOINT", "http://localhost:4318"), "OTLP HTTP endpoint")
	flag.StringVar(&cfg.gatewayURL, "gateway-url", envDefault("AI_GATEWAY_BASE_URL", "http://127.0.0.1:3000"), "ai-gateway base URL")
	flag.StringVar(&cfg.model, "model", envDefault("AI_MODEL", "gpt-5.2"), "model to call through ai-gateway")
	flag.StringVar(&cfg.apiKey, "api-key", firstEnv("AGENT_DEMO_API_KEY", "AI_GATEWAY_API_KEY", "OPENAI_API_KEY"), "ai-gateway API key; prefer environment variable")
	flag.StringVar(&cfg.runID, "run-id", envDefault("AGENT_DEMO_RUN_ID", fmt.Sprintf("demo-%d", time.Now().Unix())), "demo agent run id")
	flag.StringVar(&cfg.issueIID, "issue-iid", envDefault("AGENT_DEMO_ISSUE_IID", "23"), "GitLab issue iid")
	flag.StringVar(&cfg.project, "project", envDefault("AGENT_DEMO_PROJECT", "infra/ai-gateway"), "GitLab project path")
	flag.StringVar(&cfg.skill, "skill", envDefault("AGENT_DEMO_SKILL", "demo"), "simulated skill name")
	flag.Parse()
	cfg.otelEndpoint = strings.TrimSpace(cfg.otelEndpoint)
	cfg.gatewayURL = strings.TrimRight(strings.TrimSpace(cfg.gatewayURL), "/")
	cfg.model = strings.TrimSpace(cfg.model)
	cfg.apiKey = strings.TrimSpace(cfg.apiKey)
	return cfg
}

func validateConfig(cfg config) error {
	if cfg.otelEndpoint == "" {
		return errors.New("missing otel endpoint")
	}
	if cfg.gatewayURL == "" {
		return errors.New("missing gateway url")
	}
	if cfg.model == "" {
		return errors.New("missing model")
	}
	if cfg.apiKey == "" {
		return errors.New("missing api key: set AGENT_DEMO_API_KEY or AI_GATEWAY_API_KEY")
	}
	return nil
}

func initTracing(ctx context.Context, cfg config) (func(context.Context) error, error) {
	exporter, err := otlptracehttp.New(ctx, buildExporterOptions(cfg.otelEndpoint)...)
	if err != nil {
		return nil, fmt.Errorf("create otlp exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewWithAttributes("",
		attribute.String("service.name", "agent-tracing-demo"),
		attribute.String("deployment.environment", "local"),
		attribute.String("agent.skill", cfg.skill),
		attribute.String("agent.run_id", cfg.runID),
	))
	if err != nil {
		return nil, fmt.Errorf("create otel resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return provider.Shutdown, nil
}

func buildExporterOptions(endpoint string) []otlptracehttp.Option {
	endpoint = strings.TrimSpace(endpoint)
	if !strings.Contains(endpoint, "://") {
		return []otlptracehttp.Option{otlptracehttp.WithEndpoint(endpoint), otlptracehttp.WithInsecure()}
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" {
		return []otlptracehttp.Option{otlptracehttp.WithEndpoint(endpoint), otlptracehttp.WithInsecure()}
	}
	options := []otlptracehttp.Option{otlptracehttp.WithEndpoint(parsed.Host)}
	if parsed.Path != "" && parsed.Path != "/" {
		options = append(options, otlptracehttp.WithURLPath(strings.TrimRight(parsed.Path, "/")))
	}
	if parsed.Scheme != "https" {
		options = append(options, otlptracehttp.WithInsecure())
	}
	return options
}

func runDemo(ctx context.Context, tracer trace.Tracer, cfg config) error {
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"agent.step.read_issue", simulatedStep("read GitLab issue #23", 60*time.Millisecond)},
		{"agent.step.inspect_code", simulatedStep("inspect skill/runtime boundary", 80*time.Millisecond)},
		{"agent.step.plan", simulatedStep("plan tracing handoff", 70*time.Millisecond)},
		{"agent.step.call_llm", func(ctx context.Context) error { return callGateway(ctx, cfg) }},
		{"agent.step.test", simulatedStep("check trace/log/langfuse assertions", 60*time.Millisecond)},
		{"agent.step.summary", simulatedStep("write validation summary", 50*time.Millisecond)},
	}
	for _, step := range steps {
		if err := runStep(ctx, tracer, step.name, step.fn); err != nil {
			return err
		}
	}
	return nil
}

func runStep(ctx context.Context, tracer trace.Tracer, name string, fn func(context.Context) error) error {
	ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindInternal), trace.WithAttributes(
		attribute.String("agent.step.name", name),
	))
	defer span.End()
	if err := fn(ctx); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return fmt.Errorf("%s: %w", name, err)
	}
	span.SetStatus(codes.Ok, "")
	return nil
}

func simulatedStep(description string, delay time.Duration) func(context.Context) error {
	return func(ctx context.Context) error {
		span := trace.SpanFromContext(ctx)
		span.SetAttributes(attribute.String("agent.step.description", description))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			return nil
		}
	}
}

func callGateway(ctx context.Context, cfg config) error {
	payload := map[string]interface{}{
		"model": cfg.model,
		"messages": []map[string]string{{
			"role":    "user",
			"content": "Return exactly: agent-tracing-demo-ok",
		}},
		"max_tokens": 16,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := cfg.gatewayURL + "/v1/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+normalizeAPIKey(cfg.apiKey))
	req.Header.Set("x-agent-run-id", cfg.runID)
	req.Header.Set("x-agent-skill", cfg.skill)
	req.Header.Set("x-gitlab-project", cfg.project)
	req.Header.Set("x-gitlab-issue-iid", cfg.issueIID)
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))

	traceparent := req.Header.Get("traceparent")
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attribute.String("http.request.method", http.MethodPost),
		attribute.String("url.full", url),
		attribute.String("gen_ai.request.model", cfg.model),
		attribute.String("traceparent", traceparent),
	)
	fmt.Printf("llm_call_traceparent=%s\n", traceparent)

	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	fmt.Printf("gateway_http_code=%d\n", resp.StatusCode)

	var decoded chatResponse
	if err := json.Unmarshal(respBody, &decoded); err == nil {
		if decoded.Error != nil {
			span.SetAttributes(attribute.String("error.type", decoded.Error.Type))
			return fmt.Errorf("gateway error: %s", decoded.Error.Message)
		}
		span.SetAttributes(
			attribute.String("gen_ai.response.model", decoded.Model),
			attribute.String("ai_gateway.response.id", decoded.ID),
		)
		if len(decoded.Choices) > 0 {
			content := strings.TrimSpace(decoded.Choices[0].Message.Content)
			if len(content) > 80 {
				content = content[:80]
			}
			fmt.Printf("gateway_response_content=%s\n", content)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gateway returned status %d", resp.StatusCode)
	}
	return nil
}

func normalizeAPIKey(key string) string {
	key = strings.TrimSpace(key)
	key = strings.TrimPrefix(key, "Bearer ")
	key = strings.TrimPrefix(key, "bearer ")
	if strings.HasPrefix(key, "sk-") {
		return key
	}
	return "sk-" + key
}

func envDefault(name string, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func firstEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}
