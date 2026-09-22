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
	"github.com/samber/lo"
)

const (
	aiProviderAnthropic = "anthropic"
	aiProviderGemini    = "gemini"
	aiProviderClaudeCLI = "claude"
	aiProviderOllama    = "ollama"

	defaultAnthropicModel = "claude-sonnet-4-5-20250929"
	defaultGeminiModel    = "gemini-3-flash"
	defaultClaudeCLIModel = "sonnet"
	defaultOllamaModel    = "glm-5.3-flash:cloud"

	defaultAIMaxTokens = 500
)

type aiCommitSettings struct {
	provider string
	model    string
	envKey   string
}

// Anthropic API types for making direct API calls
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
	Content []anthropicContent `json:"content"`
	Error   *anthropicError    `json:"error,omitempty"`
}

type anthropicContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type anthropicError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Gemini API types for making direct API calls
type geminiRequest struct {
	Contents         []geminiContent        `json:"contents"`
	GenerationConfig geminiGenerationConfig `json:"generationConfig"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens int `json:"maxOutputTokens"`
}

type geminiResponse struct {
	Candidates []geminiCandidate `json:"candidates"`
	Error      *geminiError      `json:"error,omitempty"`
}

type geminiCandidate struct {
	Content geminiContent `json:"content"`
}

type geminiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

// Ollama Cloud API types. Ollama Cloud speaks the OpenAI chat-completions
// wire format at https://ollama.com/v1/chat/completions.
type ollamaRequest struct {
	Model     string          `json:"model"`
	Messages  []ollamaMessage `json:"messages"`
	MaxTokens int             `json:"max_tokens"`
}

type ollamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ollamaResponse struct {
	Choices []ollamaChoice `json:"choices"`
	Error   *ollamaError   `json:"error,omitempty"`
}

type ollamaChoice struct {
	Message ollamaMessage `json:"message"`
}

type ollamaError struct {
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

func resolveAICommitSettings(aiConfig config.AIConfig) aiCommitSettings {
	provider := strings.ToLower(strings.TrimSpace(aiConfig.Provider))
	if provider == "" {
		provider = aiProviderClaudeCLI
	}

	model := strings.TrimSpace(aiConfig.Model)

	switch provider {
	case aiProviderGemini:
		if model == "" {
			model = defaultGeminiModel
		}
		return aiCommitSettings{
			provider: aiProviderGemini,
			model:    model,
			envKey:   "GEMINI_API_KEY",
		}
	case aiProviderAnthropic:
		if model == "" {
			model = defaultAnthropicModel
		}
		return aiCommitSettings{
			provider: aiProviderAnthropic,
			model:    model,
			envKey:   "ANTHROPIC_API_KEY",
		}
	case aiProviderOllama:
		if model == "" {
			model = defaultOllamaModel
		}
		return aiCommitSettings{
			provider: aiProviderOllama,
			model:    model,
			envKey:   "OLLAMA_API_KEY",
		}
	default:
		// The claude CLI authenticates with its own stored OAuth credentials,
		// so there is no envKey to look up. Pin Sonnet rather than inheriting
		// the CLI's default, which is a heavier model than a commit message needs.
		if model == "" {
			model = defaultClaudeCLIModel
		}
		return aiCommitSettings{
			provider: aiProviderClaudeCLI,
			model:    model,
			envKey:   "",
		}
	}
}

// GenerateAICommitMessage calls the configured LLM provider to create
// a commit message based on the staged changes.
//
// Returns the generated message, or an empty string if:
// - AI is disabled in config
// - The API call fails and fallbackOnError is true
// - The API call times out
func (gui *Gui) GenerateAICommitMessage() string {
	gui.c.LogAction("Generate AI Commit Message")
	aiConfig := gui.Config.GetUserConfig().Git.AI

	if !aiConfig.Enabled {
		gui.c.LogCommand("AI commit generation is disabled in config", false)
		return ""
	}

	settings := resolveAICommitSettings(aiConfig)
	if aiConfig.Provider != "" && strings.ToLower(strings.TrimSpace(aiConfig.Provider)) != settings.provider {
		gui.c.LogCommand(fmt.Sprintf("Unknown AI provider %q, using claude CLI", aiConfig.Provider), false)
	}

	var apiKey string
	if settings.envKey != "" {
		var err error
		apiKey, err = loadEnvValue(settings.envKey)
		if err != nil || apiKey == "" {
			gui.c.LogCommand(fmt.Sprintf("Error: %s not found in .env file: %v", settings.envKey, err), false)
			gui.c.Toast(fmt.Sprintf("AI commit failed: %v", err))
			return ""
		}
	}

	gui.c.LogCommand("Getting staged diff...", false)
	gui.c.Toast("Generating AI commit message...")
	diff, err := gui.getStagedDiff()
	if err != nil {
		gui.c.LogCommand(fmt.Sprintf("Error: Failed to get staged diff: %v", err), false)
		if aiConfig.FallbackOnError {
			return ""
		}
		return ""
	}

	if diff == "" {
		gui.c.LogCommand("No staged changes found", false)
		return ""
	}

	prompt := aiConfig.Prompt
	if prompt == "" {
		prompt = defaultCommitPrompt
		gui.c.LogCommand("Using default commit message prompt", false)
	} else {
		gui.c.LogCommand("Using custom prompt from config", false)
	}

	fullPrompt := fmt.Sprintf("%s\n\n```diff\n%s\n```", prompt, diff)

	timeout := aiConfig.Timeout
	if timeout == 0 {
		// The claude CLI boots a session before it answers, so it needs a far
		// more generous default than a direct HTTP call does.
		if settings.provider == aiProviderClaudeCLI {
			timeout = 60
		} else {
			timeout = 10
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	gui.c.LogCommand(fmt.Sprintf("Calling %s (%s, timeout: %ds)...", settings.provider, settings.model, timeout), false)
	startTime := time.Now()
	message, err := gui.callCommitMessageAPI(ctx, settings, apiKey, fullPrompt)
	elapsed := time.Since(startTime)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			gui.c.LogCommand("Error: AI commit generation timed out", false)
		} else {
			gui.c.LogCommand(fmt.Sprintf("Error: AI commit generation failed: %v", err), false)
		}
		if aiConfig.FallbackOnError {
			return ""
		}
		return ""
	}

	gui.c.LogCommand(fmt.Sprintf("AI generated commit message (%d characters) (%dms)", len(message), elapsed.Milliseconds()), false)

	message = cleanMarkdownFormatting(message)

	gui.c.LogCommand("Successfully generated and cleaned commit message", false)
	gui.c.Toast("AI commit message generated successfully")

	return message
}

func (gui *Gui) callCommitMessageAPI(ctx context.Context, settings aiCommitSettings, apiKey string, prompt string) (string, error) {
	switch settings.provider {
	case aiProviderGemini:
		return gui.callGeminiAPI(ctx, settings.model, apiKey, prompt)
	case aiProviderAnthropic:
		return gui.callAnthropicAPI(ctx, settings.model, apiKey, prompt)
	case aiProviderOllama:
		return gui.callOllamaAPI(ctx, settings.model, apiKey, prompt)
	default:
		return gui.callClaudeCLI(ctx, settings.model, prompt)
	}
}

// callClaudeCLI shells out to the `claude` CLI in print mode, which
// authenticates with the OAuth credentials the CLI already holds. This bills
// the Claude subscription rather than metered API credits.
//
// ANTHROPIC_API_KEY is stripped from the child environment on purpose: when it
// is present the CLI prefers it over the stored OAuth token, which silently
// routes the request back to the metered API.
func (gui *Gui) callClaudeCLI(ctx context.Context, model string, prompt string) (string, error) {
	args := []string{"-p"}
	if model != "" {
		args = append(args, "--model", model)
	}

	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Env = environWithout("ANTHROPIC_API_KEY")

	// The prompt goes in on stdin, never as an argv. A user prompt whose line
	// begins with "-" would otherwise be parsed as a CLI flag, and a large
	// staged diff could blow past the system's argument-length limit.
	cmd.Stdin = strings.NewReader(prompt)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("claude CLI timed out")
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("claude CLI failed: %s", msg)
	}

	out := strings.TrimSpace(stdout.String())
	if out == "" {
		return "", fmt.Errorf("claude CLI returned no output")
	}
	return extractCLIMessage(out), nil
}

// fencedBlockRegex matches a fenced code block and captures its contents.
var fencedBlockRegex = regexp.MustCompile("(?s)```[a-zA-Z]*\n(.*?)```")

// extractCLIMessage pulls the commit message out of the claude CLI's stdout.
//
// The CLI runs the user's full configuration, so hooks and skill-resolution
// notices can prepend commentary to the answer. When the model fences its
// reply, that fence is the only part we want; otherwise fall back to the whole
// output with known preamble lines dropped.
func extractCLIMessage(out string) string {
	if m := fencedBlockRegex.FindStringSubmatch(out); m != nil {
		if inner := strings.TrimSpace(m[1]); inner != "" {
			return inner
		}
	}

	lines := strings.Split(out, "\n")
	for len(lines) > 0 && strings.HasPrefix(strings.TrimSpace(lines[0]), "Resolved skill:") {
		lines = lines[1:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// environWithout returns the current environment minus the named variable.
func environWithout(key string) []string {
	prefix := key + "="
	return lo.Filter(os.Environ(), func(kv string, _ int) bool {
		return !strings.HasPrefix(kv, prefix)
	})
}

// getStagedDiff retrieves the diff of staged changes
func (gui *Gui) getStagedDiff() (string, error) {
	cmd := exec.Command("git", "diff", "--cached")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git diff failed: %w", err)
	}
	return string(output), nil
}

// callAnthropicAPI makes a direct HTTP call to the Anthropic API
func (gui *Gui) callAnthropicAPI(ctx context.Context, model string, apiKey string, prompt string) (string, error) {
	reqBody := anthropicRequest{
		Model:     model,
		MaxTokens: defaultAIMaxTokens,
		Messages: []anthropicMessage{
			{
				Role:    "user",
				Content: prompt,
			},
		},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.anthropic.com/v1/messages", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(body))
	}

	var apiResp anthropicResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	if apiResp.Error != nil {
		return "", fmt.Errorf("API error: %s", apiResp.Error.Message)
	}

	if len(apiResp.Content) == 0 {
		return "", fmt.Errorf("API returned no content")
	}

	return apiResp.Content[0].Text, nil
}

// callGeminiAPI makes a direct HTTP call to the Google Gemini API
func (gui *Gui) callGeminiAPI(ctx context.Context, model string, apiKey string, prompt string) (string, error) {
	reqBody := geminiRequest{
		Contents: []geminiContent{
			{
				Parts: []geminiPart{
					{Text: prompt},
				},
			},
		},
		GenerationConfig: geminiGenerationConfig{
			MaxOutputTokens: defaultAIMaxTokens,
		},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	url := fmt.Sprintf("https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent", model)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(body))
	}

	var apiResp geminiResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	if apiResp.Error != nil {
		return "", fmt.Errorf("API error: %s", apiResp.Error.Message)
	}

	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("API returned no content")
	}

	return apiResp.Candidates[0].Content.Parts[0].Text, nil
}

// callOllamaAPI makes a direct HTTP call to Ollama Cloud's OpenAI-compatible
// chat-completions endpoint.
func (gui *Gui) callOllamaAPI(ctx context.Context, model string, apiKey string, prompt string) (string, error) {
	reqBody := ollamaRequest{
		Model: model,
		Messages: []ollamaMessage{
			{
				Role:    "user",
				Content: prompt,
			},
		},
		MaxTokens: defaultAIMaxTokens,
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://ollama.com/v1/chat/completions", bytes.NewBuffer(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("API request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("API returned status %d: %s", resp.StatusCode, string(body))
	}

	var apiResp ollamaResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return "", fmt.Errorf("failed to parse response: %w", err)
	}

	if apiResp.Error != nil {
		return "", fmt.Errorf("API error: %s", apiResp.Error.Message)
	}

	if len(apiResp.Choices) == 0 {
		return "", fmt.Errorf("API returned no content")
	}

	return apiResp.Choices[0].Message.Content, nil
}

// loadEnvValue reads a key from the .env file in the lazygit config directory.
func loadEnvValue(key string) (string, error) {
	envPath := filepath.Join(config.ConfigDir(), ".env")
	f, err := os.Open(envPath)
	if err != nil {
		return "", fmt.Errorf("cannot open %s: %w", envPath, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	prefix := key + "="
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(line[len(prefix):]), nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("failed to read %s: %w", envPath, err)
	}
	return "", fmt.Errorf("%s not found in %s", key, envPath)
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
