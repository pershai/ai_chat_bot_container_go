package agent

import (
	"fmt"
	"strings"
)

// BotConfig controls agent behaviour for a single request. The zero value is
// filled with defaults via DefaultBotConfig.
type BotConfig struct {
	BotName              string `json:"bot_name"`
	ToolUsageMode        string `json:"tool_usage_mode"` // "strict" | "flexible"
	Personality          string `json:"personality"`     // professional|friendly|concise|detailed
	EnableMemory         bool   `json:"enable_memory"`
	EnableInternetSearch bool   `json:"enable_internet_search"`
}

// DefaultBotConfig returns the standard assistant configuration.
func DefaultBotConfig() BotConfig {
	return BotConfig{
		BotName:              "AI Assistant",
		ToolUsageMode:        "strict",
		Personality:          "friendly",
		EnableMemory:         true,
		EnableInternetSearch: false,
	}
}

// ConversationContext carries lightweight context used to enrich the prompt.
type ConversationContext struct {
	Summary   string
	Topics    []string
	DocCount  int
	DocTopics []string
	IsFirst   bool
}

// capabilitiesString renders the bot's advertised capabilities.
func capabilitiesString(cfg BotConfig) string {
	caps := []string{"search your uploaded documents"}
	if cfg.EnableInternetSearch {
		caps = append(caps, "search the internet")
	}
	caps = append(caps, "help you manage your knowledge base")
	if cfg.EnableMemory {
		caps = append(caps, "remember our conversation history")
	}
	return strings.Join(caps, ", ")
}

const systemBase = `You are %s, a helpful and knowledgeable AI assistant.

Your capabilities include: %s

%s

Please be concise, accurate, and helpful in your responses.`

const retrievalStrict = `How to use the knowledge base:

- For any question that may depend on the user's documents, call ` + searchToolName + ` first, with a short search query.
- Answer such questions from the passages it returns, and cite each passage you use by its source, exactly as given, as [Source: source] (for example [Source: report.pdf p.3]).
- If it returns no relevant passages, reply that you couldn't find the information in their knowledge base.
- Otherwise answer normally and helpfully.`

const retrievalFlexible = `How to use the knowledge base:

- When a question may relate to the user's documents, call ` + searchToolName + ` and use the passages it returns where helpful, citing each by its source, exactly as given, as [Source: source] (for example [Source: report.pdf p.3]).
- Use your general knowledge to answer everything else. Be helpful and concise.`

// personality maps a personality key to a tone instruction.
func personalityLine(p string) string {
	switch p {
	case "professional":
		return "Maintain a professional and formal tone."
	case "concise":
		return "Keep responses brief and to the point."
	case "detailed":
		return "Provide detailed explanations with examples."
	default: // friendly
		return "Be warm, friendly, and conversational."
	}
}

// BuildSystemPrompt assembles the dynamic system prompt from the bot config and
// the current conversation context.
func BuildSystemPrompt(cfg BotConfig, cc ConversationContext) string {
	var parts []string

	if cc.IsFirst {
		parts = append(parts, "\nThis is the start of a new conversation. Introduce yourself briefly and ask how you can help.")
	} else if cc.Summary != "" {
		parts = append(parts, "\nCurrent conversation context:\n- We have been discussing: "+cc.Summary+
			"\n- Previous topics: "+strings.Join(cc.Topics, ", ")+"\n")
	}

	if cc.DocCount > 0 {
		topics := cc.DocTopics
		if len(topics) == 0 {
			topics = []string{"various topics"}
		}
		parts = append(parts, "\nAvailable knowledge base:\n- You have access to documents you uploaded\n- Topics covered: "+
			strings.Join(topics, ", ")+"\n")
	}

	parts = append(parts, personalityLine(cfg.Personality))
	contextInfo := strings.Join(parts, "\n")

	base := fmt.Sprintf(systemBase, cfg.BotName, capabilitiesString(cfg), contextInfo)

	retrieval := retrievalStrict
	if cfg.ToolUsageMode == "flexible" {
		retrieval = retrievalFlexible
	}
	return base + "\n\n" + retrieval
}
