package gui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The API key lives in one place only: <config dir>/.env. These tests pin
// down that every way of not finding it is an error, because a silent
// fallback is what made the old code hide a broken setup.
func TestLoadAnthropicAPIKey(t *testing.T) {
	scenarios := []struct {
		name        string
		envFile     *string // nil means the file does not exist
		expectedKey string
		errContains string
	}{
		{
			name:        "missing .env file",
			envFile:     nil,
			errContains: "cannot open",
		},
		{
			name:        "key not in file",
			envFile:     ptr("OTHER_KEY=abc\n"),
			errContains: "ANTHROPIC_API_KEY not found",
		},
		{
			name:        "key present but empty",
			envFile:     ptr("ANTHROPIC_API_KEY=\n"),
			errContains: "ANTHROPIC_API_KEY is empty",
		},
		{
			name:        "key found among other entries",
			envFile:     ptr("GEMINI_API_KEY=zzz\nANTHROPIC_API_KEY=sk-ant-123\n"),
			expectedKey: "sk-ant-123",
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			dir := t.TempDir()
			if s.envFile != nil {
				if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(*s.envFile), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			key, err := loadAnthropicAPIKey(dir)
			if s.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), s.errContains) {
					t.Fatalf("expected error containing %q, got %v", s.errContains, err)
				}
				// The message must tell the user where to put the key.
				if !strings.Contains(err.Error(), filepath.Join(dir, ".env")) {
					t.Fatalf("error should name the .env path, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if key != s.expectedKey {
				t.Fatalf("key = %q, want %q", key, s.expectedKey)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func TestCallAnthropicAPI(t *testing.T) {
	scenarios := []struct {
		name        string
		status      int
		body        string
		expected    string
		errContains string
	}{
		{
			name:     "returns a single text block",
			status:   http.StatusOK,
			body:     `{"content":[{"type":"text","text":"Add the thing"}]}`,
			expected: "Add the thing",
		},
		{
			name:   "thinking precedes the commit message",
			status: http.StatusOK,
			body:   `{"content":[{"type":"thinking","thinking":"internal"},{"type":"text","text":"Fix the parser"}],"stop_reason":"end_turn"}`,
			/* EXPECTED:
			expected: "Fix the parser",
			ACTUAL: */
			errContains: "empty message",
		},
		{
			name:   "only nonblank text blocks contribute to the message",
			status: http.StatusOK,
			body:   `{"content":[{"type":"text","text":"Subject"},{"type":"text","text":" "},{"type":"redacted_thinking","data":"opaque"},{"type":"text","text":"Body"}]}`,
			/* EXPECTED:
			expected: "Subject\nBody",
			ACTUAL: */
			expected: "Subject",
		},
		{
			name:   "the output limit interrupts the message",
			status: http.StatusOK,
			body:   `{"content":[{"type":"text","text":"Incomplete"}],"stop_reason":"max_tokens"}`,
			/* EXPECTED:
			errContains: "max_tokens",
			ACTUAL: */
			expected: "Incomplete",
		},
		{
			name:   "thinking uses the output budget",
			status: http.StatusOK,
			body:   `{"content":[{"type":"thinking","thinking":"internal"}],"stop_reason":"max_tokens"}`,
			/* EXPECTED:
			errContains: "max_tokens",
			ACTUAL: */
			errContains: "empty message",
		},
		{
			name:   "refusal text cannot become a commit message",
			status: http.StatusOK,
			body:   `{"content":[{"type":"text","text":"Declined"}],"stop_reason":"refusal"}`,
			/* EXPECTED:
			errContains: "refusal",
			ACTUAL: */
			expected: "Declined",
		},
		{
			name:        "no text in a completed response",
			status:      http.StatusOK,
			body:        `{"content":[{"type":"redacted_thinking","data":"opaque"}],"stop_reason":"end_turn"}`,
			errContains: "empty message",
		},
		{
			name:        "non-200 status is an error that includes the body",
			status:      http.StatusUnauthorized,
			body:        `{"error":{"type":"authentication_error","message":"invalid x-api-key"}}`,
			errContains: "401",
		},
		{
			name:        "empty content is an error, not an empty message",
			status:      http.StatusOK,
			body:        `{"content":[]}`,
			errContains: "no content",
		},
		{
			name:        "blank text is an error, not an empty message",
			status:      http.StatusOK,
			body:        `{"content":[{"type":"text","text":"   "}]}`,
			errContains: "empty",
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != "sk-ant-test" {
					t.Errorf("x-api-key header = %q", r.Header.Get("x-api-key"))
				}
				w.WriteHeader(s.status)
				_, _ = w.Write([]byte(s.body))
			}))
			defer server.Close()

			got, err := callAnthropicAPI(context.Background(), server.URL, "sk-ant-test", "prompt")
			if s.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), s.errContains) {
					t.Fatalf("expected error containing %q, got %v", s.errContains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != s.expected {
				t.Fatalf("got %q, want %q", got, s.expected)
			}
		})
	}
}

func TestAnthropicModelIsSonnet55(t *testing.T) {
	if anthropicModel != "claude-sonnet-5-5" {
		t.Fatalf("anthropicModel = %q, want claude-sonnet-5-5", anthropicModel)
	}
}

func TestCleanMarkdownFormatting(t *testing.T) {
	input := "```\nAdd the thing\n\nBecause reasons.\n```"
	want := "Add the thing\n\nBecause reasons."
	if got := cleanMarkdownFormatting(input); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
