package middleware

import (
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/tracing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func OTelMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !tracing.Enabled() || c.Request == nil {
			c.Next()
			return
		}

		ctx := otel.GetTextMapPropagator().Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))
		spanName := fmt.Sprintf("HTTP %s %s", c.Request.Method, c.Request.URL.Path)
		ctx, span := tracing.Tracer().Start(ctx, spanName, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
			attribute.String("http.request.method", c.Request.Method),
			attribute.String("url.path", c.Request.URL.Path),
			attribute.String("client.address", c.ClientIP()),
		))
		c.Request = c.Request.WithContext(ctx)

		traceparent := tracing.Traceparent(span)
		if traceparent != "" {
			c.Set(tracing.ContextTraceparentKey, traceparent)
			c.Header("traceparent", traceparent)
		}
		sc := span.SpanContext()
		if sc.IsValid() {
			c.Set(tracing.ContextTraceIDKey, sc.TraceID().String())
			c.Set(tracing.ContextSpanIDKey, sc.SpanID().String())
		}

		c.Next()

		if route := c.FullPath(); route != "" {
			span.SetName(fmt.Sprintf("HTTP %s %s", c.Request.Method, route))
			span.SetAttributes(attribute.String("http.route", route))
		}
		tracing.SetSpanMetadata(span, tracing.RequestMetadataFromGin(c, nil))
		span.SetAttributes(
			attribute.String("ai_gateway.request_id", c.GetString(common.RequestIdKey)),
			attribute.String("ai_gateway.route_tag", c.GetString(RouteTagKey)),
			attribute.Int("http.response.status_code", c.Writer.Status()),
		)
		if c.Writer.Status() >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, http.StatusText(c.Writer.Status()))
		} else {
			span.SetStatus(codes.Ok, "")
		}
		span.End()
	}
}
