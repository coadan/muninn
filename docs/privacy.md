# Privacy and data model

Muninn reports normalized metadata needed to improve cost per completed task.
It does not report:

- prompts or conversation messages;
- raw command arguments or tool output;
- absolute paths or provider session identifiers;
- secrets or arbitrary user prose.

Model and effort labels are bounded. Lineage identifiers are one-way digests
used only for aggregation. Command, output, and failure classifications use
fixed labels. For configured locally owned executables, Muninn may retain a
normalized long flag name such as `json`, but never its value or surrounding
arguments. Code Mode calls retain only validated nested tool names and, for
concurrent batches, the nested call count—not code, tool arguments, or result
content. MCP tool names (`mcp__<server>__<tool>`) are stored as `mcp:` plus a
short digest of the full name, so neither the server nor the tool name is stored
in the index or a report. The digest is unsalted: it keeps distinct MCP tools
apart and comparable across machines, but someone who guesses a name can confirm
the guess by hashing it. A configured `toolCalls` selector still matches the raw
name through its digest. A tool call that never ran because the user declined
it, a permission policy denied it, or a hook blocked it retains only a fixed
refusal label, never the refusal message. A turn opener retains only a fixed
trigger label (such as `person` or `ci-event`), never the prompt or the
sender. External diagnostic fingerprints are
rehashed. Structured diagnostics may retain validated repository-relative
test-file paths, but never raw reports, grep text, test titles, database names,
servers, absolute paths, or failure messages.

Guidance attribution retains only a validated artifact kind and logical name.
Repository instructions and documentation use repository-relative paths;
skills use their bounded directory name. Guidance may include byte or estimated
token counts. Absolute skill paths, instruction text, load commands, and loaded
content never enter reports.

Provider ingestion remains behind an adapter boundary. Provider-specific call
IDs and paths may be used transiently while ingesting, but shared analysis,
storage, findings, and reports operate on the normalized model.

SQLite is the incremental local index. The normalized model remains exportable
for later analytical consumers without making them part of the ingestion
contract.
