// Package logging provides a shared structured (JSON) slog logger.
package logging

import (
	"log/slog"
	"os"
)

// New returns a JSON structured logger writing to stdout at info level.
func New() *slog.Logger {
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	return slog.New(handler)
}
