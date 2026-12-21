package config

import (
	"testing"
	"time"
)

func TestLoad_ChatTimeout(t *testing.T) {
	tests := []struct {
		name  string
		value string // "" leaves CHAT_TIMEOUT empty
		want  time.Duration
	}{
		{name: "default", value: "", want: 45 * time.Second},
		{name: "duration", value: "90s", want: 90 * time.Second},
		{name: "minutes", value: "2m", want: 2 * time.Minute},
		{name: "not a duration", value: "45", want: 45 * time.Second},
		{name: "zero", value: "0s", want: 45 * time.Second},
		{name: "negative", value: "-5s", want: 45 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GEMINI_API_KEY", "key")
			t.Setenv("JWT_SECRET_KEY", "secret")
			t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
			t.Setenv("CHAT_TIMEOUT", tt.value)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.ChatTimeout != tt.want {
				t.Errorf("ChatTimeout = %v, want %v", cfg.ChatTimeout, tt.want)
			}
		})
	}
}

func TestLoad_DocumentMaxChunks(t *testing.T) {
	tests := []struct {
		name  string
		value string // "" leaves DOCUMENT_MAX_CHUNKS empty
		want  int    // 0: not set, ingest applies its default
	}{
		{name: "not set", value: "", want: 0},
		{name: "number", value: "400", want: 400},
		{name: "not a number", value: "lots", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GEMINI_API_KEY", "key")
			t.Setenv("JWT_SECRET_KEY", "secret")
			t.Setenv("DATABASE_URL", "postgres://u:p@localhost:5432/db")
			t.Setenv("DOCUMENT_MAX_CHUNKS", tt.value)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.DocumentMaxChunks != tt.want {
				t.Errorf("DocumentMaxChunks = %d, want %d", cfg.DocumentMaxChunks, tt.want)
			}
		})
	}
}
