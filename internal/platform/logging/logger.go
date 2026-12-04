package logging

import (
	"io"
	"log/slog"
	"os"
)

// New creates a structured JSON slog.Logger configured with the given level.
func New(level slog.Level, out io.Writer) *slog.Logger {
	if out == nil {
		out = os.Stdout
	}
	handler := slog.NewJSONHandler(out, &slog.HandlerOptions{
		Level: level,
	})
	return slog.New(handler)
}
