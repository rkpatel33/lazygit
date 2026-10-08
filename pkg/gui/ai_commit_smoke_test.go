//go:build smoke

package gui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jesseduffield/lazygit/pkg/config"
)

// Real API call with the key from ~/.config/lazygit/.env. Fails (never skips)
// when the key is missing, matching the production behavior.
func TestSmokeAnthropicCommitMessage(t *testing.T) {
	apiKey, err := loadAnthropicAPIKey(config.ConfigDir())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	prompt := "Write a one-line git commit message for this change: add a smoke test for AI commit messages. Reply with only the message."
	message, err := callAnthropicAPI(ctx, anthropicEndpoint, apiKey, prompt)
	if err != nil {
		t.Fatalf("API call failed: %v", err)
	}
	if strings.TrimSpace(cleanMarkdownFormatting(message)) == "" {
		t.Fatal("empty message")
	}
	t.Logf("%s commit message: %q", anthropicModel, message)
}
