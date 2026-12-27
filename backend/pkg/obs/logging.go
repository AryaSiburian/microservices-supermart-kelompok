package obs

import (
	"context"
	"io"
	"log/slog"
	"os"

	"go.opentelemetry.io/otel/trace"
)

type traceContextHandler struct {
	next    slog.Handler
	service string
}

func (h *traceContextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *traceContextHandler) Handle(ctx context.Context, r slog.Record) error {
	attrs := make([]slog.Attr, 0, 3)
	attrs = append(attrs, slog.String("service", h.service))

	if ctx != nil {
		sc := trace.SpanContextFromContext(ctx)
		if sc.IsValid() {
			attrs = append(attrs,
				slog.String("trace_id", sc.TraceID().String()),
				slog.String("span_id", sc.SpanID().String()),
			)
		}
	}

	rec := r.Clone()
	rec.AddAttrs(attrs...)
	return h.next.Handle(ctx, rec)
}

func (h *traceContextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &traceContextHandler{next: h.next.WithAttrs(attrs), service: h.service}
}

func (h *traceContextHandler) WithGroup(name string) slog.Handler {
	return &traceContextHandler{next: h.next.WithGroup(name), service: h.service}
}

// NewLogger creates a JSON slog.Logger that automatically attaches service, trace_id, and span_id from ctx.
func NewLogger(serviceName string) *slog.Logger {
	return NewLoggerWithWriter(serviceName, os.Stdout)
}

// NewLoggerWithWriter creates a trace-aware JSON slog.Logger writing to w (useful for tests).
func NewLoggerWithWriter(serviceName string, w io.Writer) *slog.Logger {
	base := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})
	return slog.New(&traceContextHandler{next: base, service: serviceName})
}
