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
	// sessionEventProviderCost carries a provider's cumulative cost. It is
	// telemetry, not task activity: it never opens, extends, or ends a turn.
	sessionEventProviderCost = "provider_cost"
	// sessionEventDelivery is a delivery the provider recorded outside a tool
	// call, such as a pull request being opened. It carries no identifiers.
	sessionEventDelivery = "delivery"
	// sessionEventTurnStart marks a record that opens a turn, labelled with
	// what woke the session (TurnTrigger). It only feeds the time ledger
	// (session_time_ledger.go); task, skill and outcome accounting skip it.
	sessionEventTurnStart = "turn_start"
)

// Turn triggers are the fixed vocabulary for what opened a turn. Adapters map
// structured provider markers onto them and never keep prompt text.
const (
	turnTriggerPerson         = "person"
	turnTriggerCIEvent        = "ci-event"
	turnTriggerBackgroundTask = "background-task"
	turnTriggerPeerSession    = "peer-session"
	turnTriggerAgent          = "agent"
	turnTriggerHarness        = "harness"
	turnTriggerUnclassified   = "unclassified"
)

func normalizedTurnTrigger(trigger string) string {
	switch trigger {
	case turnTriggerPerson, turnTriggerCIEvent, turnTriggerBackgroundTask,
		turnTriggerPeerSession, turnTriggerAgent, turnTriggerHarness:
		return trigger
	default:
		return turnTriggerUnclassified
	}
}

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
	// UnrecognizedRecords and UnrecognizedContentBlocks count source records
	// and message content blocks whose type the adapter does not know. They
	// make provider format drift visible as numbers; type names are never kept.
	UnrecognizedRecords       int
	UnrecognizedContentBlocks int
	Events                    []normalizedSessionEvent
}

type normalizedSessionEvent struct {
	Sequence          int
	OccurredAt        time.Time
	Kind              string
	ToolName          string
	Family            string
	Shape             string
	ReadSearch        bool // The call's own command reads or searches at any step.
	NestedToolContext string
	FirstFamily       string
	LastFamily        string
	ToolRound         int
	CallOccurredAt    time.Time
	// Unblocked marks a tool result the agent was not waiting on, such as a
	// background task's completion notification; it spans no tool time.
	Unblocked                     bool
	Failed                        bool
	GuidanceReadSucceeded         bool // Positive adapter evidence, not merely absence of failure.
	Refusal                       string
	Truncated                     bool
	OutputBytes                   int64
	FailureReason                 string
	FailureContext                string
	Tokens                        normalizedTokenUsage
	Cost                          normalizedProviderCost // provider_cost events only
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
	InlineFileEdit                bool
	Diagnostic                    *normalizedDiagnosticObservation
	WorkingDirectories            []string
	InRepositoryScope             bool
	RepositoryScopeKnown          bool

	// ContextTokens is one request's input (including cached input) on a
	// token event, or the provider's pre-compaction count on a compaction.
	// Zero means unavailable; cumulative usage is never used as a fallback.
	ContextTokens       int64
	ContextWindowTokens int64 // reported model window, not a compaction setting
	CompactionTrigger   string
	TurnTrigger         string // turn_start events only; one of the turnTrigger labels
}

// normalizedGuidanceArtifact is a privacy-safe identity for context loaded by
// an agent. ID is a validated logical name, never a source path or contents.
type normalizedGuidanceArtifact struct {
	Kind            string `json:"kind"`
	ID              string `json:"id"`
	EstimatedTokens int64  `json:"estimatedTokens,omitempty"`
	// Tool success does not establish that this artifact was read successfully.
	OutcomeUnconfirmed bool `json:"outcomeUnconfirmed,omitempty"`
}

// normalizedToolName is the privacy-safe tool name every adapter stores. Claude
// Code names MCP tools "mcp__<server>__<tool>", and any provider using that form
// gets the same treatment. Server names can reveal internal systems, so an MCP
// name becomes "mcp:" plus
// a short digest of the full name: distinct MCP tools stay separable in
// per-tool metrics, but neither the server nor the tool name is retained.
// Ownership selectors still digest the raw name, so a configured toolCalls
// selector keeps matching.
func normalizedToolName(name string) string {
	name = strings.TrimSpace(name)
	if !strings.HasPrefix(strings.ToLower(name), "mcp__") {
		return name
	}
	// The digest lower-cases its input, so the label ignores case.
	return "mcp:" + ownershipSelectorDigest("mcp-tool", name)[:8]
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
