package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var makefileTargetPattern = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]{0,40})\s*:`)

func cmdInit(root string, args []string) error {
	fs := flag.NewFlagSet("muninn init", flag.ContinueOnError)
	repoRoot := root
	fs.StringVar(&repoRoot, "repo", root, "repository to scaffold .muninn.json for")
	outputPath := fs.String("output", "", "config output path (default: <repo>/.muninn.json)")
	force := fs.Bool("force", false, "overwrite existing .muninn.json")
	dryRun := fs.Bool("dry-run", false, "print generated config to stdout without writing")
	showUsage := setFlagSetUsage(
		fs,
		"muninn init [--repo <path>] [--dry-run] [--force]",
		"Scaffold a starter .muninn.json from detected repository build and test entrypoints.",
		[]string{
			"muninn init --repo . --dry-run",
			"muninn init --repo .",
		},
	)
	if flagHelpRequested(args) {
		showUsage()
		return flag.ErrHelp
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: muninn init [flags]")
	}
	resolvedRepoRoot, err := filepath.Abs(strings.TrimSpace(repoRoot))
	if err != nil {
		return fmt.Errorf("resolve --repo: %w", err)
	}
	cfg := scaffoldRepositoryConfig(resolvedRepoRoot)
	if err := validateOwnedToolConfig(cfg.OwnedTools); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if *dryRun {
		_, err := os.Stdout.Write(encoded)
		return err
	}
	target := strings.TrimSpace(*outputPath)
	if target == "" {
		target = filepath.Join(resolvedRepoRoot, ".muninn.json")
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(resolvedRepoRoot, target)
	}
	if !*force {
		if _, err := os.Stat(target); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite or --dry-run to preview)", filepath.Base(target))
		}
	}
	if err := os.WriteFile(target, encoded, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(target), err)
	}
	fmt.Fprintf(os.Stdout, "Wrote %s (%d owned tools)\n", filepath.Base(target), len(cfg.OwnedTools))
	return nil
}

type scaffoldConfigJSON struct {
	SchemaVersion       int               `json:"schemaVersion"`
	ToolingPathPrefixes []string          `json:"toolingPathPrefixes,omitempty"`
	OwnedTools          []ownedToolConfig `json:"ownedTools"`
}

func scaffoldRepositoryConfig(repoRoot string) scaffoldConfigJSON {
	cfg := scaffoldConfigJSON{
		SchemaVersion: 1,
		OwnedTools:    []ownedToolConfig{},
	}
	for _, dir := range []string{"tools", "scripts", "tooling"} {
		if dirExists(filepath.Join(repoRoot, dir)) {
			cfg.ToolingPathPrefixes = append(cfg.ToolingPathPrefixes, dir+"/")
		}
	}
	sort.Strings(cfg.ToolingPathPrefixes)

	if fileExists(filepath.Join(repoRoot, "Makefile")) {
		if ops := detectMakefileOperations(filepath.Join(repoRoot, "Makefile")); len(ops) > 0 {
			cfg.OwnedTools = append(cfg.OwnedTools, ownedToolConfig{
				ID:             "make",
				Executables:    []string{"make"},
				OperationsOnly: true,
				Operations:     ops,
			})
		}
	}
	if fileExists(filepath.Join(repoRoot, "go.mod")) {
		cfg.OwnedTools = append(cfg.OwnedTools, ownedToolConfig{
			ID:             "go",
			Executables:    []string{"go"},
			OperationsOnly: true,
			Operations: []ownedOperationConfig{
				{ID: "test", Args: []string{"test"}, Kind: "verification-broad", ExpectedWait: true},
				{ID: "vet", Args: []string{"vet"}, Kind: "verification-focused"},
				{ID: "build", Args: []string{"build"}, Kind: "verification-focused"},
			},
		})
	}
	if fileExists(filepath.Join(repoRoot, "Cargo.toml")) {
		cfg.OwnedTools = append(cfg.OwnedTools, ownedToolConfig{
			ID:             "cargo",
			Executables:    []string{"cargo"},
			OperationsOnly: true,
			Operations: []ownedOperationConfig{
				{ID: "test", Args: []string{"test"}, Kind: "verification-broad", ExpectedWait: true},
				{ID: "clippy", Args: []string{"clippy"}, Kind: "verification-focused"},
				{ID: "build", Args: []string{"build"}, Kind: "verification-focused"},
			},
		})
	}
	if fileExists(filepath.Join(repoRoot, "package.json")) {
		if ops := detectNPMScriptOperations(filepath.Join(repoRoot, "package.json")); len(ops) > 0 {
			cfg.OwnedTools = append(cfg.OwnedTools, ownedToolConfig{
				ID:             "npm",
				Executables:    []string{"npm", "pnpm", "yarn"},
				OperationsOnly: true,
				Operations:     ops,
			})
		}
	}
	if fileExists(filepath.Join(repoRoot, "pyproject.toml")) || fileExists(filepath.Join(repoRoot, "pytest.ini")) {
		cfg.OwnedTools = append(cfg.OwnedTools, ownedToolConfig{
			ID:             "pytest",
			Executables:    []string{"pytest"},
			OperationsOnly: false,
			Operations: []ownedOperationConfig{
				{ID: "test", Args: []string{"*"}, Kind: "verification-broad", ExpectedWait: true},
			},
		})
	}
	return cfg
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func detectMakefileOperations(path string) []ownedOperationConfig {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	targets := map[string]bool{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		match := makefileTargetPattern.FindStringSubmatch(scanner.Text())
		if len(match) == 2 {
			targets[match[1]] = true
		}
	}
	var ops []ownedOperationConfig
	candidates := []struct {
		name         string
		kind         string
		expectedWait bool
	}{
		{"help", "help", false},
		{"check", "verification-broad", true},
		{"test", "verification-broad", true},
		{"lint", "verification-focused", false},
		{"build", "verification-focused", false},
		{"install", "verification-focused", false},
	}
	for _, c := range candidates {
		if targets[c.name] {
			ops = append(ops, ownedOperationConfig{
				ID:           c.name,
				Args:         []string{c.name},
				Kind:         c.kind,
				ExpectedWait: c.expectedWait,
			})
		}
	}
	return ops
}

func detectNPMScriptOperations(path string) []ownedOperationConfig {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(raw, &pkg) != nil || len(pkg.Scripts) == 0 {
		return nil
	}
	var ops []ownedOperationConfig
	candidates := []struct {
		name         string
		args         []string
		kind         string
		expectedWait bool
	}{
		{"test", []string{"test"}, "verification-broad", true},
		{"lint", []string{"run", "lint"}, "verification-focused", false},
		{"build", []string{"run", "build"}, "verification-focused", false},
		{"typecheck", []string{"run", "typecheck"}, "verification-focused", false},
	}
	for _, c := range candidates {
		if _, ok := pkg.Scripts[c.name]; ok {
			ops = append(ops, ownedOperationConfig{
				ID:           c.name,
				Args:         c.args,
				Kind:         c.kind,
				ExpectedWait: c.expectedWait,
			})
		}
	}
	return ops
}
