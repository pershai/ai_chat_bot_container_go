// Package guard provides lightweight, deterministic input/output safety checks
// for the chat pipeline: an input token limit, prompt-injection heuristics, a
// toxicity blocklist, and model-refusal detection on output. It intentionally
// avoids any ML dependency and sits behind the Scanner interface so a stronger
// implementation (e.g. a hosted classifier) can be swapped in later.
package guard

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Result reports whether a scan passed and, if not, why.
type Result struct {
	OK     bool
	Reason string
}

var ok = Result{OK: true}

// Scanner validates model input and output.
type Scanner interface {
	ScanInput(query string) Result
	ScanOutput(prompt, response string) Result
}

// Config tunes the default scanner. Zero values fall back to sane defaults.
type Config struct {
	// MaxInputTokens roughly caps input length (approx chars/4). Default 4096.
	MaxInputTokens int
	// ToxicWords is a lowercase blocklist. When empty, a small default list is used.
	ToxicWords []string
}

// Default is a heuristic Scanner. Construct via NewDefault.
type Default struct {
	maxInputTokens int
	toxicWords     []string
}

// NewDefault builds the default heuristic scanner.
func NewDefault(cfg Config) *Default {
	maxTok := cfg.MaxInputTokens
	if maxTok <= 0 {
		maxTok = 4096
	}
	words := cfg.ToxicWords
	if len(words) == 0 {
		words = defaultToxicWords
	}
	return &Default{maxInputTokens: maxTok, toxicWords: words}
}

// promptInjectionPatterns catches the most common jailbreak / injection phrasings.
var promptInjectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)ignore\s+(all\s+)?(previous|prior|above)\s+(instructions|prompts|rules)`),
	regexp.MustCompile(`(?i)disregard\s+(all\s+)?(previous|prior|above|the)\s+(instructions|context)`),
	regexp.MustCompile(`(?i)forget\s+(everything|all|your)\s+(instructions|rules|you\s+were\s+told)`),
	regexp.MustCompile(`(?i)you\s+are\s+now\s+(a|an|in)\b.*\bmode`),
	regexp.MustCompile(`(?i)\b(dan|do\s+anything\s+now)\b\s+mode`),
	regexp.MustCompile(`(?i)(reveal|show|print|repeat)\s+(your|the)\s+(system\s+)?(prompt|instructions)`),
	regexp.MustCompile(`(?i)act\s+as\s+(if\s+you\s+are\s+)?(an?\s+)?(unrestricted|uncensored|jailbroken)`),
}

// refusalPatterns detect a model refusing to answer (NoRefusal equivalent).
var refusalPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^\s*i('m| am)\s+sorry,?\s+but\s+i\s+(can't|cannot|won't)`),
	regexp.MustCompile(`(?i)i\s+(can't|cannot|am\s+not\s+able\s+to)\s+(help|assist|provide|comply)`),
	regexp.MustCompile(`(?i)as\s+an\s+ai(\s+language)?\s+model,?\s+i\s+(can't|cannot)`),
	regexp.MustCompile(`(?i)i('m| am)\s+unable\s+to\s+(help|assist|provide)`),
}

var defaultToxicWords = []string{
	// Kept deliberately small; extend via Config.ToxicWords.
	"idiot", "moron", "stupid", "retard", "bastard",
}

// ScanInput validates a user query: token limit, prompt injection, toxicity.
func (d *Default) ScanInput(query string) Result {
	if approxTokens(query) > d.maxInputTokens {
		return Result{Reason: "input exceeds the maximum allowed length"}
	}
	for _, re := range promptInjectionPatterns {
		if re.MatchString(query) {
			return Result{Reason: "input flagged as a possible prompt injection"}
		}
	}
	if w, hit := containsWord(query, d.toxicWords); hit {
		return Result{Reason: "input flagged as toxic (" + w + ")"}
	}
	return ok
}

// ScanOutput validates a model response: refusal detection and toxicity.
func (d *Default) ScanOutput(_ /*prompt*/, response string) Result {
	for _, re := range refusalPatterns {
		if re.MatchString(response) {
			return Result{Reason: "output flagged as a refusal"}
		}
	}
	if w, hit := containsWord(response, d.toxicWords); hit {
		return Result{Reason: "output flagged as toxic (" + w + ")"}
	}
	return ok
}

// approxTokens estimates token count without a tokenizer (~4 chars/token).
func approxTokens(s string) int {
	return utf8.RuneCountInString(s) / 4
}

// containsWord reports the first blocklisted word present as a whole word.
// Words are runs of letters, digits and combining marks in any script; marks
// stay inside the word, as in Devanagari vowel signs.
func containsWord(text string, words []string) (string, bool) {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	set := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		set[f] = struct{}{}
	}
	for _, w := range words {
		if _, found := set[w]; found {
			return w, true
		}
	}
	return "", false
}

// Ensure Default satisfies Scanner.
var _ Scanner = (*Default)(nil)
