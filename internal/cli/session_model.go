package cli

import (
	"strings"
	"time"
)

const (
	sessionEventToolCall   = "tool_call"
	sessionEventToolOutput = "tool_output"
	sessionEventToken      = "token"
	sessionEventComplete   = "complete"
	sessionEventCompaction = "compaction"
)

// normalizedSession is the provider-neutral boundary between ingestion and
// storage/reporting. SourcePath and CWD are local index metadata only and must
// never be emitted by reports.
type normalizedSession struct {
	Provider         string
	SourcePath       string
	CWD              string
	Model            string
	ReasoningEffort  string
	AgentKind        string
	LineageKey       string
	ParentLineageKey string
	SpawnStatus      string
	Events           []normalizedSessionEvent
}

type normalizedSessionEvent struct {
	Sequence                      int
	OccurredAt                    time.Time
	Kind                          string
	ToolName                      string
	Family                        string
	Shape                         string
	NestedToolContext             string
	FirstFamily                   string
	LastFamily                    string
	ToolRound                     int
	CallOccurredAt                time.Time
	Failed                        bool
	Truncated                     bool
	OutputBytes                   int64
	FailureReason                 string
	FailureContext                string
	Tokens                        normalizedTokenUsage
	SelectorDigests               []string
	CommandCandidates             []ownedCommandInvocation
	OwnedOperations               []string
	BypassedOperations            []string
	OwnedFlags                    []string
	OwnedFlagScopes               []string
	OperationTask                 string
	OperationAttributionAmbiguous bool
	OperationContinues            bool
	ConcurrentBatch               bool
	ConcurrentBatchSize           int
	TargetCandidates              []string
	Targets                       []string
	GuidanceArtifacts             []normalizedGuidanceArtifact
	InlineBytes                   int64
	Diagnostic                    *normalizedDiagnosticObservation
	WorkingDirectories            []string
	InRepositoryScope             bool
	RepositoryScopeKnown          bool
}

// normalizedGuidanceArtifact is a privacy-safe identity for context loaded by
// an agent. ID is a validated logical name, never a source path or contents.
type normalizedGuidanceArtifact struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	EstimatedTokens int64  `json:"estimatedTokens,omitempty"`
}

func isEditTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "apply_patch", "edit_file", "write_file":
		return true
	default:
		return false
	}
}

func isShellExecTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "exec", "exec_command", "run_command":
		return true
	default:
		return false
	}
}

func isContinuationPollTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "wait", "write_stdin", "manage_task":
		return true
	default:
		return false
	}
}
