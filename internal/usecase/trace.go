package usecase

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var tracer = otel.Tracer("order-sync/usecase")

// jobSpan continues the trace that started when the order was submitted.
func jobSpan(ctx context.Context, name, traceparent, orderID, tenantID string, attempt int) (context.Context, trace.Span) {
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
	return tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindConsumer), trace.WithAttributes(
		attribute.String("order.id", orderID),
		attribute.String("tenant.id", tenantID),
		attribute.Int("job.attempt", attempt),
	))
}
