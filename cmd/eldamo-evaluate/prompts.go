package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

//go:embed prompts.json
var defaultPromptsJSON []byte

// PromptCase represents a single A2A prompt in an evaluation suite.
type PromptCase struct {
	ID    string `json:"id"`
	Skill string `json:"skill"`
	Text  string `json:"text"`
}

// loadPrompts reads a JSON prompt file when path is non-empty, or returns the
// embedded canonical prompt set matching docs/model-evaluation.md.
func loadPrompts(path string) ([]PromptCase, error) {
	raw := defaultPromptsJSON
	if strings.TrimSpace(path) != "" {
		var err error
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read prompts file %q: %w", path, err)
		}
	}

	var cases []PromptCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse prompts JSON: %w", err)
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("prompt suite is empty")
	}
	for i, c := range cases {
		if strings.TrimSpace(c.ID) == "" || strings.TrimSpace(c.Text) == "" {
			return nil, fmt.Errorf("prompt #%d must have non-empty id and text", i)
		}
	}
	return cases, nil
}

// filterPrompts narrows cases to those matching skillFilter (case-insensitive).
// An empty filter returns cases unchanged.
func filterPrompts(cases []PromptCase, skillFilter string) []PromptCase {
	want := strings.ToLower(strings.TrimSpace(skillFilter))
	if want == "" {
		return cases
	}
	out := make([]PromptCase, 0, len(cases))
	for _, c := range cases {
		if strings.ToLower(strings.TrimSpace(c.Skill)) == want {
			out = append(out, c)
		}
	}
	return out
}
