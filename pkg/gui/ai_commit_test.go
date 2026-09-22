package gui

import (
	"testing"

	"github.com/jesseduffield/lazygit/pkg/config"
)

func TestResolveAICommitSettings(t *testing.T) {
	tests := []struct {
		name     string
		config   config.AIConfig
		provider string
		model    string
		envKey   string
	}{
		{
			name:     "defaults to the claude CLI, which needs no api key",
			config:   config.AIConfig{},
			provider: aiProviderClaudeCLI,
			model:    defaultClaudeCLIModel,
			envKey:   "",
		},
		{
			name: "explicit claude CLI model override",
			config: config.AIConfig{
				Provider: "claude",
				Model:    "opus",
			},
			provider: aiProviderClaudeCLI,
			model:    "opus",
			envKey:   "",
		},
		{
			name: "unknown provider falls back to the claude CLI",
			config: config.AIConfig{
				Provider: "notarealprovider",
			},
			provider: aiProviderClaudeCLI,
			model:    defaultClaudeCLIModel,
			envKey:   "",
		},
		{
			name: "explicit anthropic still uses the metered api",
			config: config.AIConfig{
				Provider: "anthropic",
			},
			provider: aiProviderAnthropic,
			model:    defaultAnthropicModel,
			envKey:   "ANTHROPIC_API_KEY",
		},
		{
			name: "explicit anthropic model override",
			config: config.AIConfig{
				Provider: "anthropic",
				Model:    "claude-opus-4-20250514",
			},
			provider: aiProviderAnthropic,
			model:    "claude-opus-4-20250514",
			envKey:   "ANTHROPIC_API_KEY",
		},
		{
			name: "gemini defaults",
			config: config.AIConfig{
				Provider: "gemini",
			},
			provider: aiProviderGemini,
			model:    defaultGeminiModel,
			envKey:   "GEMINI_API_KEY",
		},
		{
			name: "gemini model override",
			config: config.AIConfig{
				Provider: "gemini",
				Model:    "gemini-2.5-flash-lite",
			},
			provider: aiProviderGemini,
			model:    "gemini-2.5-flash-lite",
			envKey:   "GEMINI_API_KEY",
		},
		{
			name: "ollama cloud defaults",
			config: config.AIConfig{
				Provider: "ollama",
			},
			provider: aiProviderOllama,
			model:    defaultOllamaModel,
			envKey:   "OLLAMA_API_KEY",
		},
		{
			name: "ollama cloud model override",
			config: config.AIConfig{
				Provider: "ollama",
				Model:    "qwen3-coder:480b-cloud",
			},
			provider: aiProviderOllama,
			model:    "qwen3-coder:480b-cloud",
			envKey:   "OLLAMA_API_KEY",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := resolveAICommitSettings(tt.config)
			if settings.provider != tt.provider {
				t.Fatalf("provider = %q, want %q", settings.provider, tt.provider)
			}
			if settings.model != tt.model {
				t.Fatalf("model = %q, want %q", settings.model, tt.model)
			}
			if settings.envKey != tt.envKey {
				t.Fatalf("envKey = %q, want %q", settings.envKey, tt.envKey)
			}
		})
	}
}

func TestExtractCLIMessage(t *testing.T) {
	scenarios := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "fenced block after a hook preamble",
			input:    "Resolved skill: rp-git-commit — not applicable.\n\n```\nfeat: add claude CLI provider\n```",
			expected: "feat: add claude CLI provider",
		},
		{
			name:     "bare message with no fence",
			input:    "feat: add claude CLI provider",
			expected: "feat: add claude CLI provider",
		},
		{
			name:     "preamble with no fence",
			input:    "Resolved skill: something\nfeat: add claude CLI provider",
			expected: "feat: add claude CLI provider",
		},
		{
			name:     "multi-line body inside fence",
			input:    "```\nfeat: add provider\n\nLonger body text.\n```",
			expected: "feat: add provider\n\nLonger body text.",
		},
		{
			name:     "language-tagged fence",
			input:    "```text\nfix: handle empty diff\n```",
			expected: "fix: handle empty diff",
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			if actual := extractCLIMessage(s.input); actual != s.expected {
				t.Errorf("expected %q, got %q", s.expected, actual)
			}
		})
	}
}
