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
