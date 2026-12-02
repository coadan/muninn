package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestToolingPathPrefixesConfigAndLever(t *testing.T) {
	root := t.TempDir()
	raw := `{
		"schemaVersion": 1,
		"toolingPathPrefixes": ["devtools", "internal/harness/"]
	}`
	if err := os.WriteFile(filepath.Join(root, ".muninn.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadRepositoryConfig(root, "")
	if err != nil {
		t.Fatalf("loadRepositoryConfig: %v", err)
	}
	if len(cfg.ToolingPathPrefixes) != 2 ||
		cfg.ToolingPathPrefixes[0] != "devtools/" ||
		cfg.ToolingPathPrefixes[1] != "internal/harness/" {
		t.Fatalf("unexpected ToolingPathPrefixes: %v", cfg.ToolingPathPrefixes)
	}
	lever, confidence := sessionFindingLever(
		sessionFinding{Category: "code-structure", Target: "devtools/runner.go"},
		cfg.ToolingPathPrefixes...,
	)
	if lever != "tooling" || confidence != "high" {
		t.Fatalf("expected tooling/high for custom prefix, got %s/%s", lever, confidence)
	}
	if _, err := normalizeToolingPathPrefixes([]string{"/abs/path"}); err == nil {
		t.Fatal("expected absolute toolingPathPrefixes to fail")
	}
	if _, err := normalizeToolingPathPrefixes([]string{"../escape"}); err == nil {
		t.Fatal("expected escaping toolingPathPrefixes to fail")
	}
}

func TestVerificationOperationKindImpliesExpectedWait(t *testing.T) {
	catalog := newOwnershipCatalog([]ownedToolConfig{{
		ID:          "repo-cli",
		Executables: []string{"repo-cli"},
		Operations: []ownedOperationConfig{{
			ID:   "check",
			Args: []string{"check"},
			Kind: "verification-broad",
		}},
	}})
	if !expectedProgressWait(normalizedSessionEvent{Family: "other shell"}, []string{"repo-cli/check"}, catalog) {
		t.Fatal("expected verification-broad operation to be treated as expected wait")
	}
}
