package cli

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type antigravityConversationSummary struct {
	ConversationID       string
	WorkspacePath        string
	ParentConversationID string
	NestingDepth         int
	Status               string
	Killed               bool
}

type antigravitySummaryCacheEntry struct {
	size    int64
	modTime int64
	rows    map[string]antigravityConversationSummary
}

var antigravitySummaryCache = struct {
	mu      sync.Mutex
	entries map[string]antigravitySummaryCacheEntry
}{
	entries: map[string]antigravitySummaryCacheEntry{},
}

func antigravitySessionMetadata(discovery sessionDiscovery) map[string]normalizedSessionMetadata {
	dbPath := findAntigravitySummariesDB(discovery.Dirs)
	var summaries map[string]antigravityConversationSummary
	if dbPath != "" {
		summaries = loadAntigravitySummariesMap(dbPath)
	}
	metadata := map[string]normalizedSessionMetadata{}
	for _, path := range discovery.Files {
		var entry normalizedSessionMetadata
		hasEntry := false
		if conversationID := antigravityConversationIDFromPath(path); conversationID != "" {
			if summary, ok := summaries[conversationID]; ok {
				entry = antigravityMetadataFromSummary(summary)
				hasEntry = true
			}
		}
		if model := readAntigravityTranscriptModel(path); model != "" {
			entry.Model = model
			hasEntry = true
		}
		if hasEntry {
			metadata[filepath.Clean(path)] = entry
		}
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func readAntigravityTranscriptModel(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 16*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"model"`)) {
			continue
		}
		var step struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(line, &step) == nil && strings.TrimSpace(step.Model) != "" {
			return normalizedProviderLabel(step.Model)
		}
	}
	return ""
}

func antigravityMetadataFromSummary(summary antigravityConversationSummary) normalizedSessionMetadata {
	entry := normalizedSessionMetadata{
		AgentKind:   "root",
		LineageKey:  ownershipSelectorDigest("provider-thread", summary.ConversationID),
		SpawnStatus: antigravitySpawnStatus(summary.Status, summary.Killed),
	}
	if summary.ParentConversationID != "" {
		entry.AgentKind = "subagent"
		entry.ParentLineageKey = ownershipSelectorDigest("provider-thread", summary.ParentConversationID)
	} else if summary.NestingDepth > 0 {
		entry.AgentKind = "subagent"
	}
	return entry
}

func antigravitySpawnStatus(status string, killed bool) string {
	if killed {
		return "cancelled"
	}
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "CASCADE_RUN_STATUS_IDLE":
		return "completed"
	case "CASCADE_RUN_STATUS_RUNNING":
		return "running"
	default:
		return normalizedSpawnStatus(status)
	}
}

func loadAntigravityConversationSummary(transcriptPath string) (antigravityConversationSummary, bool) {
	conversationID := antigravityConversationIDFromPath(transcriptPath)
	if conversationID == "" {
		return antigravityConversationSummary{}, false
	}
	dbPath := antigravitySummariesDBForTranscript(transcriptPath)
	if dbPath == "" {
		return antigravityConversationSummary{}, false
	}
	summaries := loadAntigravitySummariesMap(dbPath)
	summary, ok := summaries[conversationID]
	return summary, ok
}

func antigravityConversationIDFromPath(transcriptPath string) string {
	cleaned := filepath.Clean(transcriptPath)
	logsDir := filepath.Dir(cleaned)
	if filepath.Base(logsDir) != "logs" {
		return ""
	}
	sysDir := filepath.Dir(logsDir)
	if filepath.Base(sysDir) != ".system_generated" {
		return ""
	}
	conversationDir := filepath.Dir(sysDir)
	id := strings.TrimSpace(filepath.Base(conversationDir))
	if id == "" || id == "." || id == string(filepath.Separator) {
		return ""
	}
	return id
}

func antigravitySummariesDBForTranscript(transcriptPath string) string {
	cleaned := filepath.Clean(transcriptPath)
	// <appDataDir>/brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl
	conversationDir := filepath.Dir(filepath.Dir(filepath.Dir(cleaned)))
	brainDir := filepath.Dir(conversationDir)
	return findAntigravitySummariesDB([]string{brainDir, conversationDir})
}

func findAntigravitySummariesDB(sessionDirs []string) string {
	for _, sessionDir := range sessionDirs {
		cleaned := filepath.Clean(sessionDir)
		for _, candidate := range []string{
			filepath.Join(filepath.Dir(cleaned), "conversation_summaries.db"),
			filepath.Join(cleaned, "conversation_summaries.db"),
		} {
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
				return candidate
			}
		}
	}
	return ""
}

func loadAntigravitySummariesMap(dbPath string) map[string]antigravityConversationSummary {
	info, err := os.Stat(dbPath)
	if err != nil {
		return nil
	}
	cleaned := filepath.Clean(dbPath)
	antigravitySummaryCache.mu.Lock()
	if cached, ok := antigravitySummaryCache.entries[cleaned]; ok &&
		cached.size == info.Size() && cached.modTime == info.ModTime().UnixNano() {
		antigravitySummaryCache.mu.Unlock()
		return cached.rows
	}
	antigravitySummaryCache.mu.Unlock()

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(cleaned)+"?mode=ro")
	if err != nil {
		return nil
	}
	defer db.Close()

	rows, err := db.Query(`SELECT
		conversation_id,
		COALESCE(workspace_uris, ''),
		COALESCE(parent_conversation_id, ''),
		COALESCE(nesting_depth, 0),
		COALESCE(status, ''),
		COALESCE(killed, 0)
		FROM conversation_summaries`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	result := map[string]antigravityConversationSummary{}
	for rows.Next() {
		var id, workspaceURIs, parentID, status string
		var nestingDepth int
		var killed bool
		if rows.Scan(&id, &workspaceURIs, &parentID, &nestingDepth, &status, &killed) != nil {
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		result[id] = antigravityConversationSummary{
			ConversationID:       id,
			WorkspacePath:        antigravityFirstWorkspacePath(workspaceURIs),
			ParentConversationID: strings.TrimSpace(parentID),
			NestingDepth:         nestingDepth,
			Status:               strings.TrimSpace(status),
			Killed:               killed,
		}
	}

	antigravitySummaryCache.mu.Lock()
	antigravitySummaryCache.entries[cleaned] = antigravitySummaryCacheEntry{
		size:    info.Size(),
		modTime: info.ModTime().UnixNano(),
		rows:    result,
	}
	antigravitySummaryCache.mu.Unlock()
	return result
}

func antigravityFirstWorkspacePath(rawURIs string) string {
	rawURIs = strings.TrimSpace(rawURIs)
	if rawURIs == "" {
		return ""
	}
	var uris []string
	if err := json.Unmarshal([]byte(rawURIs), &uris); err != nil {
		return ""
	}
	for _, raw := range uris {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(raw), "file://") {
			if parsed, err := url.Parse(raw); err == nil && parsed.Path != "" {
				return filepath.Clean(parsed.Path)
			}
			return filepath.Clean(strings.TrimPrefix(raw, "file://"))
		}
		if filepath.IsAbs(raw) {
			return filepath.Clean(raw)
		}
	}
	return ""
}

func antigravityGuidanceArtifactSizes(workspaceRoot string, ids []string) map[string]int64 {
	wanted := map[string]bool{}
	for _, id := range ids {
		if guidanceArtifactIDPattern.MatchString(id) {
			wanted[id] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	sizes := map[string]int64{}
	roots := []string{
		filepath.Join(workspaceRoot, ".agent", "skills"),
		filepath.Join(workspaceRoot, ".gemini", "skills"),
	}
	if envHome := strings.TrimSpace(os.Getenv("ANTIGRAVITY_HOME")); envHome != "" {
		roots = append(roots, filepath.Join(envHome, "builtin", "skills"))
	} else if home, err := os.UserHomeDir(); err == nil {
		roots = append(
			roots,
			filepath.Join(home, ".gemini", "antigravity", "builtin", "skills"),
			filepath.Join(home, ".gemini", "config", "plugins"),
		)
	}
	for _, root := range roots {
		collectGuidanceArtifactSizes(root, wanted, sizes)
	}
	return sizes
}
