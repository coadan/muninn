package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func resolveAntigravitySessionsDir(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		resolved, err := filepath.Abs(strings.TrimSpace(explicit))
		if err != nil {
			return "", fmt.Errorf("resolve --sessions-dir: %w", err)
		}
		if !dirExists(resolved) {
			return "", fmt.Errorf("Antigravity sessions directory does not exist: %s", resolved)
		}
		if brainDir := filepath.Join(resolved, "brain"); dirExists(brainDir) {
			return brainDir, nil
		}
		return resolved, nil
	}
	if envHome := strings.TrimSpace(os.Getenv("ANTIGRAVITY_HOME")); envHome != "" {
		resolved, err := filepath.Abs(envHome)
		if err != nil {
			return "", fmt.Errorf("resolve ANTIGRAVITY_HOME: %w", err)
		}
		if brainDir := filepath.Join(resolved, "brain"); dirExists(brainDir) {
			return brainDir, nil
		}
		if dirExists(resolved) {
			return resolved, nil
		}
		return "", fmt.Errorf("Antigravity sessions directory does not exist: %s", resolved)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory: %w", err)
	}
	brainDir := filepath.Join(home, ".gemini", "antigravity", "brain")
	if !dirExists(brainDir) {
		return "", fmt.Errorf("Antigravity sessions directory does not exist: %s", brainDir)
	}
	return brainDir, nil
}

func discoverAntigravitySessionSource(explicit string, _ bool) (sessionDiscovery, error) {
	resolved, err := resolveAntigravitySessionsDir(explicit)
	if err != nil {
		return sessionDiscovery{}, err
	}
	return discoverAntigravitySessions([]string{resolved})
}

func discoverAntigravitySessions(sessionDirs []string) (sessionDiscovery, error) {
	discovery := sessionDiscovery{Dirs: append([]string(nil), sessionDirs...)}
	for _, sessionDir := range sessionDirs {
		if direct := antigravityTranscriptPath(sessionDir); direct != "" {
			discovery.Files = append(discovery.Files, direct)
			continue
		}
		entries, err := os.ReadDir(sessionDir)
		if err != nil {
			return sessionDiscovery{}, fmt.Errorf("scan Antigravity sessions in %s: %w", sessionDir, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			conversationDir := filepath.Join(sessionDir, entry.Name())
			if transcript := antigravityTranscriptPath(conversationDir); transcript != "" {
				discovery.Files = append(discovery.Files, transcript)
			}
		}
	}
	sort.Strings(discovery.Files)
	return discovery, nil
}

func antigravityTranscriptPath(conversationDir string) string {
	logsDir := filepath.Join(conversationDir, ".system_generated", "logs")
	for _, candidate := range []string{
		filepath.Join(logsDir, "transcript_full.jsonl"),
		filepath.Join(logsDir, "transcript.jsonl"),
	} {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}
