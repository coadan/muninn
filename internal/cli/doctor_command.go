package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type doctorProviderStatus struct {
	Name            string `json:"name"`
	Available       bool   `json:"available"`
	FilesDiscovered int    `json:"filesDiscovered"`
	FilesUnreadable int    `json:"filesUnreadable,omitempty"`
	Error           string `json:"error,omitempty"`
}

type doctorConfigStatus struct {
	Present             bool     `json:"present"`
	Valid               bool     `json:"valid"`
	OwnedTools          int      `json:"ownedTools"`
	OwnedOperations     int      `json:"ownedOperations"`
	SuppressedSignals   int      `json:"suppressedSignals"`
	ToolingPathPrefixes []string `json:"toolingPathPrefixes,omitempty"`
	Error               string   `json:"error,omitempty"`
}

type doctorStoreStatus struct {
	Exists        bool  `json:"exists"`
	SizeBytes     int64 `json:"sizeBytes,omitempty"`
	SchemaVersion int   `json:"schemaVersion"`
}

type doctorReport struct {
	SchemaVersion int                            `json:"schemaVersion"`
	Repository    string                         `json:"repository"`
	Providers     []doctorProviderStatus         `json:"providers"`
	Config        doctorConfigStatus             `json:"config"`
	Instructions  repositoryInstructionFootprint `json:"instructions"`
	Store         doctorStoreStatus              `json:"store"`
}

func cmdDoctor(root string, args []string) error {
	fs := flag.NewFlagSet("muninn doctor", flag.ContinueOnError)
	repoRoot := root
	fs.StringVar(&repoRoot, "repo", root, "repository to inspect")
	configPath := fs.String("config", "", "repository config path (default: <repo>/.muninn.json when present)")
	defaultStorePath, err := defaultSessionStorePath()
	if err != nil {
		return err
	}
	storePath := fs.String("db", defaultStorePath, "local privacy-safe SQLite index path")
	format := fs.String("format", "text", "output format: text or json")
	showUsage := setFlagSetUsage(
		fs,
		"muninn doctor [--repo <path>] [--config <path>] [--format text|json]",
		"Check detected local session providers, repository config validity, and index status.",
		[]string{
			"muninn doctor",
			"muninn doctor --repo . --format json",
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
		return errors.New("usage: muninn doctor [flags]")
	}
	outputFormat := strings.ToLower(strings.TrimSpace(*format))
	if outputFormat != "text" && outputFormat != "json" {
		return fmt.Errorf("unsupported --format value %q (must be text or json)", *format)
	}
	resolvedRepoRoot, err := filepath.Abs(strings.TrimSpace(repoRoot))
	if err != nil {
		return fmt.Errorf("resolve --repo: %w", err)
	}

	report := buildDoctorReport(resolvedRepoRoot, *configPath, *storePath)
	if outputFormat == "json" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	writeDoctorTextReport(os.Stdout, report)
	return nil
}

func buildDoctorReport(repoRoot, explicitConfig, storePath string) doctorReport {
	report := doctorReport{
		SchemaVersion: 1,
		Repository:    filepath.Base(repoRoot),
		Instructions:  inspectRepositoryInstructions(repoRoot, allSessionProviders),
		Store: doctorStoreStatus{
			SchemaVersion: sessionStoreSchemaVersion,
		},
	}

	for _, name := range availableSessionProviders() {
		provider, err := resolveSessionSource(name)
		if err != nil {
			report.Providers = append(report.Providers, doctorProviderStatus{
				Name:  name,
				Error: err.Error(),
			})
			continue
		}
		discovery, err := provider.Discover("", false)
		if err != nil {
			report.Providers = append(report.Providers, doctorProviderStatus{
				Name:      name,
				Available: false,
			})
			continue
		}
		report.Providers = append(report.Providers, doctorProviderStatus{
			Name:            name,
			Available:       true,
			FilesDiscovered: len(discovery.Files),
			FilesUnreadable: discovery.FilesUnreadable,
		})
	}

	cfgFile := strings.TrimSpace(explicitConfig)
	if cfgFile == "" {
		cfgFile = filepath.Join(repoRoot, ".muninn.json")
	} else if !filepath.IsAbs(cfgFile) {
		cfgFile = filepath.Join(repoRoot, cfgFile)
	}
	if info, err := os.Stat(cfgFile); err == nil && info.Mode().IsRegular() {
		report.Config.Present = true
	}
	if cfg, err := loadRepositoryConfig(repoRoot, explicitConfig); err != nil {
		report.Config.Valid = false
		report.Config.Error = err.Error()
	} else {
		report.Config.Valid = true
		report.Config.OwnedTools = len(cfg.OwnedTools)
		for _, tool := range cfg.OwnedTools {
			report.Config.OwnedOperations += len(tool.Operations)
		}
		report.Config.SuppressedSignals = len(cfg.SuppressSignals)
		report.Config.ToolingPathPrefixes = cfg.ToolingPathPrefixes
	}

	if info, err := os.Stat(storePath); err == nil && info.Mode().IsRegular() {
		report.Store.Exists = true
		report.Store.SizeBytes = info.Size()
	}
	return report
}

func writeDoctorTextReport(w *os.File, report doctorReport) {
	fmt.Fprintf(w, "Muninn doctor (%s)\n\n", report.Repository)
	fmt.Fprintln(w, "Providers:")
	for _, p := range report.Providers {
		if p.Available {
			fmt.Fprintf(w, "  - %-12s available (%s session files)\n", p.Name, formatCodexCount(int64(p.FilesDiscovered)))
		} else {
			fmt.Fprintf(w, "  - %-12s not found\n", p.Name)
		}
	}
	fmt.Fprintln(w, "\nConfig:")
	if !report.Config.Present {
		fmt.Fprintln(w, "  - .muninn.json not present (using defaults; run `muninn init` to scaffold one)")
	} else if !report.Config.Valid {
		fmt.Fprintf(w, "  - .muninn.json invalid: %s\n", report.Config.Error)
	} else {
		fmt.Fprintf(
			w,
			"  - .muninn.json valid (%d owned tools, %d operations, %d suppressed signals)\n",
			report.Config.OwnedTools,
			report.Config.OwnedOperations,
			report.Config.SuppressedSignals,
		)
	}
	fmt.Fprintf(
		w,
		"\nInstructions: %d root (~%s tokens), %d scoped (~%s tokens)\n",
		report.Instructions.RootFiles,
		formatCodexCount(report.Instructions.RootEstimatedTokens),
		report.Instructions.ScopedFiles,
		formatCodexCount(report.Instructions.ScopedEstimatedTokens),
	)
	if report.Store.Exists {
		fmt.Fprintf(w, "Index cache: present (%s bytes, schema v%d)\n", formatCodexCount(report.Store.SizeBytes), report.Store.SchemaVersion)
	} else {
		fmt.Fprintf(w, "Index cache: not created yet (schema v%d)\n", report.Store.SchemaVersion)
	}
}
