// Package logging configures log/slog: JSON output, with the request id and the active trace and span
// ids attached to every record logged with a request context.
package logging

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/wduncanfraser/go-service-template/internal/platform/httpx"
)

// NewLevel returns a changeable level set to name (DEBUG, INFO, WARN or ERROR, in any case; unknown values mean
// INFO). Pass it to New, and to LevelHandler to change it while the service runs.
func NewLevel(name string) *slog.LevelVar {
	level := new(slog.LevelVar)
	if lvl, err := ParseLevel(name); err == nil {
		level.Set(lvl)
	}
	return level
}

// New returns a JSON logger that logs records at level or above.
func New(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(contextHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})})
}

// ParseLevel parses a level name (DEBUG, INFO, WARN or ERROR) in any case.
func ParseLevel(name string) (slog.Level, error) {
	var lvl slog.Level
	err := lvl.UnmarshalText([]byte(strings.ToUpper(name)))
	return lvl, err //nolint:wrapcheck // slog's message names the bad value
}

// levelBody is GET /logging's answer and PUT /logging's request.
type levelBody struct {
	Level string `json:"level"`
}

// LevelHandler serves the management port's /logging: GET answers {"level":"INFO"}, and PUT {"level":"debug"}
// changes level and answers the new one. An unknown level, or a body that isn't that JSON, is a 400 and changes
// nothing. A change is logged with logger at WARN, while the more verbose of the old and new levels applies, so
// it shows whatever the level.
func LevelHandler(level *slog.LevelVar, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			var body levelBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "the body must be {\"level\": \"<level>\"}", http.StatusBadRequest)
				return
			}
			lvl, err := ParseLevel(body.Level)
			if err != nil {
				http.Error(w, "unknown level: use DEBUG, INFO, WARN or ERROR", http.StatusBadRequest)
				return
			}
			from := level.Level()
			logChange := func() {
				logger.WarnContext(r.Context(), "log level changed",
					slog.String("from", from.String()), slog.String("to", lvl.String()))
			}
			if lvl > from { // quieter: log while the old level still applies
				logChange()
				level.Set(lvl)
			} else {
				level.Set(lvl)
				logChange()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(levelBody{Level: level.Level().String()})
	})
}

// contextHandler adds request_id, trace_id and span_id from the record's context. Use the
// *Context logging methods (slog.InfoContext, logger.ErrorContext, ...) so the context reaches it.
// They're top-level fields unless the logger has a group (WithGroup), whose members they then become.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := httpx.RequestIDFromContext(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r) //nolint:wrapcheck // decorator: pass the wrapped handler's error through
}

func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}
