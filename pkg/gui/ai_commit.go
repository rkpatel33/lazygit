package gui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jesseduffield/lazygit/pkg/config"
)

const (
	// One provider, one model, one place for the key. Everything else was
	// removed on purpose: each extra option was another way to end up with a
	// silently empty commit message.
	anthropicModel    = "claude-sonnet-5-5"
	anthropicEndpoint = "https://api.anthropic.com/v1/messages"
	anthropicAPIKey   = "ANTHROPIC_API_KEY"

	defaultAIMaxTokens = 500
	defaultAITimeout   = 30
)

// Anthropic Messages API wire types.
type anthropicRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	Messages  []anthropicMessage `json:"messages"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicResponse struct {
	StopReason string             `json:"stop_reason"`
	Content    []anthropicContent `json:"content"`
	Error      *anthropicError    `json:"error,omitempty"`
}

type anthropicContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type anthropicError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Default prompt following Claude Code's commit message style
const defaultCommitPrompt = `Generate a git commit message by analyzing the diff below.

Guidelines:
1. Summarize the nature of changes:
   - "add" = wholly new feature or file
   - "update" = enhancement to existing feature
   - "fix" = bug fix
   - "refactor" = code restructuring without behavior change
   - "test" = adding or updating tests
   - "docs" = documentation changes
   - "chore" = maintenance tasks, deps, config

2. Focus on WHY rather than WHAT:
   - Don't just describe the code changes
   - Explain the purpose and motivation
   - What problem does this solve?

3. Keep it concise:
   - 1-2 sentences for the main message
   - Add a body paragraph if changes need explanation
   - Be specific and meaningful

4. Required format:
   Your commit message here.

   🤖 Generated with lazygit AI

5. Accuracy is critical:
   - Use "add" only for completely new features
   - Use "update" for enhancements to existing code
   - Use "fix" only for actual bug fixes
   - Be precise about what changed and why

Analyze the git diff below and generate an appropriate commit message:`

// GenerateAICommitMessage asks Claude Sonnet 5.5 for a commit message for the
// staged changes. Any failure is returned as an error so the caller can show it;
// there is deliberately no empty-string fallback.
func (gui *Gui) GenerateAICommitMessage() (string, error) {
	gui.c.LogAction("Generate AI Commit Message")
	aiConfig := gui.Config.GetUserConfig().Git.AI

	apiKey, err := loadAnthropicAPIKey(config.ConfigDir())
	if err != nil {
		return "", err
	}

	gui.c.LogCommand("Getting staged diff...", false)
	diff, err := getStagedDiff()
	if err != nil {
		return "", err
	}
	if diff == "" {
		return "", fmt.Errorf("AI commit message: no staged changes")
	}

	prompt := aiConfig.Prompt
	if prompt == "" {
		prompt = defaultCommitPrompt
	}
	fullPrompt := fmt.Sprintf("%s\n\n```diff\n%s\n```", prompt, diff)

	timeout := aiConfig.Timeout
	if timeout == 0 {
		timeout = defaultAITimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	gui.c.LogCommand(fmt.Sprintf("Calling anthropic (%s, timeout: %ds)...", anthropicModel, timeout), false)
	startTime := time.Now()
	message, err := callAnthropicAPI(ctx, anthropicEndpoint, apiKey, fullPrompt)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("AI commit message timed out after %ds", timeout)
		}
		return "", err
	}
	gui.c.LogCommand(fmt.Sprintf("AI generated commit message (%d characters) (%dms)", len(message), time.Since(startTime).Milliseconds()), false)

	message = cleanMarkdownFormatting(message)
	if message == "" {
		return "", fmt.Errorf("AI commit message: model reply was empty after cleanup")
	}
	return message, nil
}

// getStagedDiff retrieves the diff of staged changes
func getStagedDiff() (string, error) {
	output, err := exec.Command("git", "diff", "--cached").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git diff failed: %w", err)
	}
	return string(output), nil
}

// callAnthropicAPI makes a direct HTTP call to the Anthropic Messages API. The
// endpoint is a parameter so tests can point it at a local server.
func callAnthropicAPI(ctx context.Context, endpoint string, apiKey string, prompt string) (string, error) {
	jsonData, err := json.Marshal(anthropicRequest{
		Model:     anthropicModel,
		MaxTokens: defaultAIMaxTokens,
		Messages:  []anthropicMessage{{Role: "user", Content: prompt}},
	})
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("Anthropic API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Anthropic API returned status %d: %s", resp.StatusCode, string(body))
	}

	var apiResp anthropicResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}
	if apiResp.Error != nil {
		return "", fmt.Errorf("Anthropic API error: %s", apiResp.Error.Message)
	}
	switch apiResp.StopReason {
	case "", "end_turn", "stop_sequence":
	default:
		return "", fmt.Errorf("Anthropic did not complete the commit message (stop reason %q)", apiResp.StopReason)
	}
	if len(apiResp.Content) == 0 {
		return "", fmt.Errorf("Anthropic API returned no content")
	}

	var parts []string
	for _, block := range apiResp.Content {
		if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		}
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("Anthropic API returned an empty message")
	}

	return strings.Join(parts, "\n"), nil
}

// loadAnthropicAPIKey reads ANTHROPIC_API_KEY from <configDir>/.env. A missing
// file, a missing key and an empty key are all errors that name the file, so
// the user knows exactly where to put the key.
func loadAnthropicAPIKey(configDir string) (string, error) {
	envPath := filepath.Join(configDir, ".env")
	f, err := os.Open(envPath)
	if err != nil {
		return "", fmt.Errorf("AI commit message: cannot open %s (it must contain %s=...): %w", envPath, anthropicAPIKey, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	prefix := anthropicAPIKey + "="
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, prefix) {
			key := strings.TrimSpace(line[len(prefix):])
			if key == "" {
				return "", fmt.Errorf("AI commit message: %s is empty in %s", anthropicAPIKey, envPath)
			}
			return key, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("AI commit message: failed to read %s: %w", envPath, err)
	}
	return "", fmt.Errorf("AI commit message: %s not found in %s", anthropicAPIKey, envPath)
}

// cleanMarkdownFormatting removes markdown code fences and backticks that
// LLMs sometimes add to responses
func cleanMarkdownFormatting(message string) string {
	re1 := regexp.MustCompile(`(?m)^` + "```" + `\w*\n?`)
	message = re1.ReplaceAllString(message, "")

	re2 := regexp.MustCompile(`(?m)\n?` + "```" + `$`)
	message = re2.ReplaceAllString(message, "")

	re3 := regexp.MustCompile(`^` + "```" + `\w*`)
	message = re3.ReplaceAllString(message, "")

	re4 := regexp.MustCompile("```" + `$`)
	message = re4.ReplaceAllString(message, "")

	message = strings.Trim(message, "`")
	message = strings.TrimSpace(message)

	re5 := regexp.MustCompile(`(?s)\n\*\*.*?\*\*:.*`)
	message = re5.ReplaceAllString(message, "")

	return strings.TrimSpace(message)
}
