package postgres

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Database spans are written by hand, only on the order's path: tracing every
// query would bury the trace under the workers' polling.
func startSpan(ctx context.Context, name string) (context.Context, trace.Span) {
	return otel.Tracer("order-sync/postgres").Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient))
}

// traceparent is stored with the job so the worker can continue the trace.
func traceparent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier.Get("traceparent")
}
