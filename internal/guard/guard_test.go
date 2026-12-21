package guard_test

import (
	"testing"

	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
)

func TestDefaultBlocklist(t *testing.T) {
	tests := []struct {
		name       string
		words      []string // Config.ToxicWords; nil = the default list
		input      string
		wantReason string // "" = the input passes
	}{
		{name: "latin word from the default list", input: "You are an idiot!", wantReason: "input flagged as toxic (idiot)"},
		{name: "latin word inside a longer word passes", input: "That was idiotic.", wantReason: ""},
		{name: "cyrillic word, any case", words: []string{"дурак"}, input: "Ты ДУРАК, понял?", wantReason: "input flagged as toxic (дурак)"},
		{name: "cyrillic word inside a longer word passes", words: []string{"дурак"}, input: "Это дураки.", wantReason: ""},
		// मूर्ख holds the combining vowel signs U+0942 and U+094D, which are
		// marks, not letters: the word must not be split at them.
		{name: "devanagari word with combining marks", words: []string{"मूर्ख"}, input: "तुम मूर्ख हो।", wantReason: "input flagged as toxic (मूर्ख)"},
		{name: "non-Latin text without blocklisted words passes", words: []string{"дурак"}, input: "Привет, как дела?", wantReason: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := guard.NewDefault(guard.Config{ToxicWords: tt.words}).ScanInput(tt.input)
			want := guard.Result{OK: tt.wantReason == "", Reason: tt.wantReason}
			if got != want {
				t.Errorf("ScanInput(%q) = %+v, want %+v", tt.input, got, want)
			}
		})
	}

	t.Run("output is checked the same way", func(t *testing.T) {
		got := guard.NewDefault(guard.Config{ToxicWords: []string{"дурак"}}).ScanOutput("", "Сам ты дурак.")
		want := guard.Result{Reason: "output flagged as toxic (дурак)"}
		if got != want {
			t.Errorf("ScanOutput() = %+v, want %+v", got, want)
		}
	})
}
