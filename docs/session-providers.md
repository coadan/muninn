# Session providers

Muninn keeps session-format parsing behind one provider adapter. Discovery and
normalization may be provider-specific; storage, findings, interventions, and
reports consume only the normalized session model.

## Add a provider

Keep provider code and fixtures under a provider-named prefix in
`internal/cli`, then add one declarative `sessionProviderAdapter` entry in
`internal/cli/session_provider.go`. A compact format can use one file. When the
responsibilities are independently substantial, use
`internal/cli/<provider>_discovery.go`,
`internal/cli/<provider>_metadata.go`, and
`internal/cli/<provider>_normalizer.go`; provider wire types stay with the
normalizer:

```go
var otherSessionProvider = sessionProviderAdapter{
	name:      "other",
	discover:  discoverOtherSessions,
	normalize: parseOtherNormalizedSession,
	metadata:  otherSessionMetadata, // optional
}
```

Then add `"other": otherSessionProvider` to `sessionProviders`.

- `name` is the stable CLI and index label and must match its
  `sessionProviders` registry key.
- `discover` resolves configured/default locations and returns the exact files
  belonging to the provider. It owns extensions, archives, and layout.
- `normalize` converts one file into `normalizedSession`.
- `metadata` optionally enriches normalized model, effort, agent kind, lineage,
  and spawn status from provider-owned local state. Omit it when unused.

Registry validation rejects mismatched names or missing required callbacks.
No cache, analysis, finding, or report code should require a provider-specific
branch.

Repository scope is derived after normalization from the session CWD and
per-tool working directories. The SQLite index stores separate privacy-safe
derived views for each repository, so a session may contribute only its
relevant events to multiple repositories without reusing another repository's
targets or configured operation IDs.

Use `TestSessionProviderContractSupportsAnotherFileFormat` as the minimal
contract test. It deliberately uses a non-JSONL filename and verifies both
direct analysis and SQLite ingestion. Add parser fixtures beside the provider
for format-specific edge cases.

## Claude Code

`--provider claude` reads Claude Code transcripts from
`$CLAUDE_CONFIG_DIR/projects` (default `~/.claude/projects`), including the
`subagents/` transcripts stored beside each session. The adapter lives in
`internal/cli/claude_discovery.go` and `internal/cli/claude_normalizer.go`, with
background tasks in `claude_background_tasks.go`, pull-request delivery in
`claude_delivery.go`, skill sizes in `claude_guidance.go`, and turn openers in
`claude_turns.go`.

- Claude Code writes one record per content block and repeats the API
  message's usage on each; usage is counted once per message ID. Cached input is
  cache reads; cache creation counts as fresh input. Reasoning tokens are
  `usage.output_tokens_details.thinking_tokens`. Claude Code counts them inside
  `output_tokens`, as Codex counts reasoning inside output, so output and total
  tokens keep the same meaning for both providers. A reasoning count above
  output is clamped to output. A repeated message whose usage differs only in
  thinking tokens adds no token event; the change is carried by the next one.
- The session model and effort are the values used on the most API messages.
  Effort is each assistant record's `perTurnEffort`, or `effort` when that is
  absent, because effort can change during a session. Ties go to the
  alphabetically first label.
- A root transcript's `cost-state` records hold the Claude Code process's
  cumulative `totalCostUSD`, `totalAPIDuration`, and `totalToolDuration`. They
  cover the session's subagents and also side requests that never appear as
  transcript messages, so they can exceed what transcript usage would price.
  Subagent transcripts carry none, so cost is never double counted. Each
  changed cost-state becomes a `provider_cost` event. It has no timestamp, so
  it is placed at the time of the preceding user, assistant, or compaction
  record; one before any such record is skipped. `totalDuration` is process
  wall time including idle time, and `modelUsage` repeats the totals per model,
  so neither is used. `thinkingDurationMs` on assistant records is not used:
  reasoning tokens already measure thinking, and the record's relation to API
  time is not documented.
- Record types and message content-block types outside the set the adapter
  knows are counted per session as format drift. Only the counts are kept,
  never the type names. The known set is the types seen in real transcripts
  plus a few that Claude Code writes elsewhere (`summary` and `progress`
  records, and the Messages API's redacted-thinking, server-tool, and document
  blocks).
- Tool names map onto the neutral vocabulary shared analysis already uses:
  `Bash` is `exec_command`; `Edit`, `MultiEdit`, `Write`, and `NotebookEdit`
  are `apply_patch`; `Agent` (and the older `Task`) is `spawn_agent`; and
  `SendMessage` is `send_message`. `Read`, `Grep`, and `Glob` keep their names
  and carry the `file reads` or `search` transition family, which shared
  analysis counts as discovery. MCP tools (`mcp__<server>__<tool>`) become
  `mcp:<digest>`, which drops the server and tool names (see
  `normalizedToolName`). Other tool names are kept only when they match a
  conservative identifier pattern.
- A turn ends at an assistant `end_turn`; `compact_boundary` records are
  compactions. A user record that opens a turn becomes a `turn_start`: its
  trigger comes from the structured `origin.kind` (`human`, `task-notification`,
  `peer`; another kind is `harness`), else from the subagent marker (`agent`)
  or the harness tag a string opens with (`<ci-monitor-event>` is `ci-event`,
  `<system-reminder>` is `harness`). Tool results, meta records without an
  origin, compaction summaries, and local-command echoes open no turn (Claude
  Code marks every peer message as meta, so the origin decides first); a record a resumed
  transcript repeats opens none again. Output saved to a tool-results file counts as truncated.
- An error result for a call that never ran is a tool refusal, not a tool
  failure. The adapter maps Claude Code's fixed result prefixes onto the
  shared labels: "The user doesn't want to ..." is `declined-by-user`;
  "Permission for this ..." (auto mode or a safety check) and "Permission to
  use ... has been denied" (a permission rule) are `denied-by-permission`;
  "PreToolUse:<Tool> hook error" is `blocked-by-hook`. Only the label is kept.
- A subagent transcript is a `subagent` session whose parent lineage is the
  digested parent session ID. Session and agent IDs are digested immediately.
- Claude Code's own task checkouts, `.claude/worktrees/<name>`, are treated as
  task worktrees like `.worktrees/<name>`: they name the task and are skipped by
  the repository instruction scan. Because such a checkout is the repository
  itself, its file targets map to the in-repository path (`pkg/...`, not
  `.claude/worktrees/<name>/pkg/...`), so reports never show the prefix and one
  file is one target across task checkouts. This is a directory convention,
  not a provider branch.
- Background shells are continuations. A `Bash` result that reports a
  background task ID (`run_in_background`, or a command moved to the background
  after its timeout) yields the command (`OperationContinues`). Until the task
  ends, a `Bash` or `Read` call that references its ID, such as a poll of its
  output file, is a `wait` that inherits the command's attribution. A poll that
  fails to read the output (too large, missing, past its end) leaves the task
  running and is no failure of the command; a failed stop keeps its failure
  and also leaves the task running. Legacy
  `TaskOutput` on a shell task is `wait`; a terminal status in its result
  header resolves the task, including a failure when the status is `failed`.
  `TaskStop` on one is `write_stdin`, the shared interrupt of a running
  command, which ends it as `interrupted process`, not a successful test or
  delivery. The harness's `<task-notification>` for the task ends
  it too, as a terminal `wait` output that is failed when the status is
  `failed` (or interrupted when `stopped`) and that times no wait, since the
  agent was not blocked. A task ends once; repeated notifications add nothing.
  Outstanding physical poll/stop results after that settlement retain their
  size and status without settling the operation again. A task that never ends counts
  as an abandoned continuation.
- `TaskOutput` and `TaskStop` on a background subagent are `wait_agent` and
  `interrupt_agent`. A task ID the session has not started keeps the tool's own
  name.
- A successful standalone foreground `gh pr create` returning only one PR URL
  emits a fixed `delivery` at the result's position, using the creation call's
  working directory. The URL is used transiently to suppress duplicates and is
  never stored. Shell bundles, background creation, or outputs with extra text
  provide no creation evidence. `pr-link` bindings add nothing, including
  delayed bindings after later edits. Shared accounting counts creation only
  when the task has pending edits; a successful `git push` or
  configured delivery operation already consumes those edits.
- Skill sizes come from the current `SKILL.md`: a bare skill ID from the
  repository's `.claude/skills/<id>` or `$CLAUDE_CONFIG_DIR/skills/<id>` (the
  repository wins), and a `plugin:skill` ID from `skills/<skill>` under each
  install path that `plugins/installed_plugins.json` lists for the plugin.
  Duplicate plugin names use the largest installed artifact deterministically.
  Organization-synced skills, whose namespace no file names, and nested
  directory-scoped skills stay unsized.
- Assistant text and thinking are never decoded. A user string or a
  `queued_command` attachment's prompt is decoded only when it opens with
  `<task-notification>`, and then only its task ID and status are read.
  Turn openers are labelled from the origin's kind, the record's flags, and
  the name of a leading tag read from the raw bytes; the origin's other fields
  and the prompt are not kept. Other prompts and attachment contents are never
  parsed into the normalized model. Claude Code has no archive or separate metadata store, so that
  adapter hook is omitted.

## Normalization contract

Every event has a provider-independent kind and timestamp. Tool calls and
outputs share a tool round. Token events contain cumulative
`normalizedTokenUsage` provider totals. A provider that reports its own cost
emits `provider_cost` events with a cumulative `normalizedProviderCost` (USD,
API milliseconds, tool milliseconds); others emit none, and their reports omit
provider cost. Cost events are bookkeeping, not activity: shared analysis
handles them before turn, episode, and session-end accounting. An adapter may count records and content blocks of unknown
types in `UnrecognizedRecords` and `UnrecognizedContentBlocks`, so format drift
shows up as a number. Session-level fields (model, effort, agent kind, lineage
keys, spawn status, and the drift counts) are stored with the session in the
SQLite index.
Completion and compaction events are explicit when the source exposes them.
Token events may also carry `ContextTokens`: one observed request's input,
including cached input, separately from cumulative usage. Adapters deduplicate
request observations before normalization; repeated/streamed usage must not
create additional samples. `ContextWindowTokens` is an optional reported model
window, not a configured compaction threshold. A compaction event may carry a
provider-reported pre-compaction count in `ContextTokens` and a fixed
`CompactionTrigger` (`auto` or `manual`); absent or unsupported metadata remains
unknown. Shared context profiling owns growth, recovery, and coverage policy.
Tool names pass through `normalizedToolName`, which replaces MCP names with a
digest. A tool output that never ran carries a fixed `Refusal` label
(`declined-by-user`, `denied-by-permission`, or `blocked-by-hook`) instead of
`Failed`; `internal/cli/tool_refusals.go` owns the labels, accounting, and
finding. Codex does not yet map its approval rejections onto these labels.
A `turn_start` event marks a record that opens a turn, with a fixed
`TurnTrigger` (`person`, `ci-event`, `background-task`, `peer-session`,
`agent`, `harness`, or `unclassified`) saying what woke the session. Only the
time ledger (`internal/cli/session_time_ledger.go`) reads it; task, skill, and
outcome accounting skip it. A provider without turn markers emits none, and
its idle time stays unclassified. Codex emits one per `task_started`: `agent`
when its turn attribution names an initiating agent (the path is not kept),
otherwise `unclassified`, since a rollout does not say whether a person or an
automation started the turn.
`Unblocked` marks a tool result the agent was not waiting on, such as a
background task's completion notification (Claude Code's
`<task-notification>`, Antigravity's task-finished system message). It keeps
its originating call time for window attribution; the time ledger never
counts it as tool time or as the answer to another open call.
A `delivery` event marks a delivery the provider records outside any tool call,
such as a pull request being opened; shared session accounting counts it like a
successful delivery operation only when the task has pending edits.
Candidates for commands and paths exist only during normalization and are
reduced to privacy-safe ownership and repository-relative attribution before
storage.

When a provider exposes an explicit or tool-mediated guidance load, its adapter
may attach a normalized guidance artifact to the tool-call event. The artifact
contains only a fixed kind and validated logical ID. Codex derives skill IDs
transiently from `SKILL.md` read candidates and discards the source path before
storage. Shared analysis owns reload accounting and findings; it never branches
on the provider wire format.

A provider may resolve current guidance sizes for validated logical IDs after
cached analysis. Codex searches only its current user, system, plugin, and
repository-local skill roots and returns the largest matching artifact when a
logical ID is duplicated. Claude Code uses project-before-user precedence for
bare IDs and the largest installed artifact for duplicate plugin IDs (see
above). Shared analysis overlays token estimates on summary
and task metrics; historical load and reload counts remain unchanged. Paths
used for resolution are transient and are never stored or reported. If the
provider cannot resolve an ID, the stored ingestion-time estimate remains.

The adapter must not pass prompts, messages, raw commands, raw output, absolute
paths, secrets, or provider session identifiers into reports. `SourcePath` and
`CWD` are local index metadata only. Provider identifiers used for lineage must
be irreversibly digested before entering the normalized model.

Do not add placeholder providers. Add a provider when representative fixtures
and real sessions are available to validate its semantics.
