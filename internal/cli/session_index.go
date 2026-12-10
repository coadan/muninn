package cli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

type sessionRefreshStats struct {
	FilesScanned    int
	FilesUnreadable int
	FilesIndexed    int
	FilesReused     int
	FilesPruned     int
}

func (store *sessionStore) refresh(ctx context.Context, provider string, discovery sessionDiscovery, repositoryRoot string, normalizer sessionNormalizer, ownership ownershipCatalog, force bool) (sessionRefreshStats, error) {
	stats := sessionRefreshStats{
		FilesScanned:    len(discovery.Files),
		FilesUnreadable: discovery.FilesUnreadable,
	}
	scopeKey := repositoryStoreScopeKey(repositoryRoot, ownership)
	type pendingSessionFile struct {
		path    string
		size    int64
		mtimeNS int64
	}
	type parsedSessionFile struct {
		pending  pendingSessionFile
		session  normalizedSession
		included bool
		failed   bool
	}

	var pending []pendingSessionFile
	for _, path := range discovery.Files {
		info, err := os.Stat(path)
		if err != nil {
			stats.FilesUnreadable++
			continue
		}
		unchanged, err := store.sourceUnchanged(ctx, provider, scopeKey, path, info.Size(), info.ModTime().UnixNano())
		if err != nil {
			return stats, err
		}
		if unchanged && !force {
			stats.FilesReused++
			continue
		}
		pending = append(pending, pendingSessionFile{
			path:    path,
			size:    info.Size(),
			mtimeNS: info.ModTime().UnixNano(),
		})
	}

	prepareFile := func(item pendingSessionFile) parsedSessionFile {
		session, err := normalizer.NormalizeSession(item.path)
		if err != nil {
			return parsedSessionFile{pending: item, failed: true}
		}
		session.Provider = provider
		session.SourcePath = item.path
		if !normalizedSessionTouchesRepository(session, repositoryRoot) {
			return parsedSessionFile{pending: item, session: session, included: false}
		}
		markRepositoryEventScope(&session, repositoryRoot)
		for index := range session.Events {
			eventCWD := eventRepositoryWorkingDirectory(session.Events[index], session.CWD, repositoryRoot)
			if isEditTool(session.Events[index].ToolName) {
				if session.Events[index].OperationTask == "" {
					session.Events[index].OperationTask = repositoryTaskForTargetCandidates(
						session.Events[index].TargetCandidates,
						eventCWD,
						repositoryRoot,
					)
				}
				session.Events[index].Targets = normalizeRepositoryEditTargets(session.Events[index].TargetCandidates, eventCWD, repositoryRoot)
			} else {
				session.Events[index].Targets = normalizeRepositoryTargets(session.Events[index].TargetCandidates, eventCWD, repositoryRoot)
			}
			session.Events[index].TargetCandidates = nil
			session.Events[index].OwnedOperations = ownership.classifyOperations(session.Events[index].CommandCandidates)
			session.Events[index].BypassedOperations = ownership.classifyBypassedOperations(session.Events[index].CommandCandidates)
			session.Events[index].OwnedFlags = ownership.classifyFlags(session.Events[index].CommandCandidates)
			session.Events[index].OwnedFlagScopes = ownership.classifyFlagScopes(session.Events[index].CommandCandidates)
			if session.Events[index].OperationTask == "" {
				session.Events[index].OperationTask = ownership.taskForInvocations(session.Events[index].CommandCandidates)
			}
			if session.Events[index].OperationTask == "" {
				session.Events[index].OperationTask = repositoryTaskForWorkingDirectory(eventCWD, repositoryRoot)
			}
			session.Events[index].CommandCandidates = nil
		}
		return parsedSessionFile{pending: item, session: session, included: true}
	}

	parsed := make([]parsedSessionFile, len(pending))
	workers := min(runtime.GOMAXPROCS(0), 8, len(pending))
	if workers <= 1 {
		for index, item := range pending {
			parsed[index] = prepareFile(item)
		}
	} else {
		jobs := make(chan int, len(pending))
		for index := range pending {
			jobs <- index
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for index := range jobs {
					parsed[index] = prepareFile(pending[index])
				}
			}()
		}
		wg.Wait()
	}

	for _, result := range parsed {
		if result.failed {
			stats.FilesUnreadable++
			continue
		}
		if err := store.replaceSession(ctx, scopeKey, result.session, result.pending.size, result.pending.mtimeNS, result.included); err != nil {
			return stats, err
		}
		if result.included {
			stats.FilesIndexed++
		}
	}
	if discovery.FilesUnreadable == 0 {
		pruned, err := store.pruneMissingSources(ctx, provider, scopeKey, discovery.Files)
		if err != nil {
			return stats, err
		}
		stats.FilesPruned = pruned
	}
	return stats, nil
}

func repositoryStoreScopeKey(repositoryRoot string, ownership ownershipCatalog) string {
	sum := sha256.Sum256([]byte(filepath.Clean(repositoryRoot) + "\x00" + ownership.cacheKey))
	return fmt.Sprintf("%x", sum[:8])
}

func (store *sessionStore) sourceUnchanged(ctx context.Context, provider, scopeKey, path string, size, mtimeNS int64) (bool, error) {
	var existingSize, existingMTime int64
	err := store.db.QueryRowContext(
		ctx,
		`SELECT size_bytes, mtime_ns FROM sources WHERE provider = ? AND scope_key = ? AND source_path = ?`,
		provider,
		scopeKey,
		path,
	).Scan(&existingSize, &existingMTime)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect indexed session source: %w", err)
	}
	return existingSize == size && existingMTime == mtimeNS, nil
}

func (store *sessionStore) pruneMissingSources(
	ctx context.Context,
	provider,
	scopeKey string,
	discoveredFiles []string,
) (int, error) {
	discovered := make(map[string]struct{}, len(discoveredFiles))
	for _, path := range discoveredFiles {
		discovered[filepath.Clean(path)] = struct{}{}
	}

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin stale session pruning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(
		ctx,
		`SELECT source_path FROM sources WHERE provider = ? AND scope_key = ?`,
		provider,
		scopeKey,
	)
	if err != nil {
		return 0, fmt.Errorf("query indexed session sources: %w", err)
	}
	var missing []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan indexed session source: %w", err)
		}
		if _, exists := discovered[filepath.Clean(path)]; !exists {
			missing = append(missing, path)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close indexed session sources: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read indexed session sources: %w", err)
	}
	pruned := 0
	for _, path := range missing {
		result, err := tx.ExecContext(
			ctx,
			`DELETE FROM sources WHERE provider = ? AND scope_key = ? AND source_path = ?`,
			provider,
			scopeKey,
			path,
		)
		if err != nil {
			return 0, fmt.Errorf("delete stale indexed session source: %w", err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("count pruned session sources: %w", err)
		}
		pruned += int(count)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit stale session pruning: %w", err)
	}
	return pruned, nil
}

func (store *sessionStore) replaceSession(
	ctx context.Context,
	scopeKey string,
	session normalizedSession,
	size,
	mtimeNS int64,
	include bool,
) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session index transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var sourceID int64
	err = tx.QueryRowContext(
		ctx,
		`INSERT INTO sources(provider, scope_key, source_path, size_bytes, mtime_ns, indexed_at_ns)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(provider, scope_key, source_path) DO UPDATE SET
		   size_bytes = excluded.size_bytes,
		   mtime_ns = excluded.mtime_ns,
		   indexed_at_ns = excluded.indexed_at_ns
		 RETURNING id`,
		session.Provider,
		scopeKey,
		session.SourcePath,
		size,
		mtimeNS,
		time.Now().UTC().UnixNano(),
	).Scan(&sourceID)
	if err != nil {
		return fmt.Errorf("upsert indexed session source: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE source_id = ?`, sourceID); err != nil {
		return fmt.Errorf("replace indexed session: %w", err)
	}
	if !include {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit excluded session index: %w", err)
		}
		return nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO sessions(
		source_id, cwd, model, reasoning_effort, agent_kind, lineage_key,
		parent_lineage_key, spawn_status, unrecognized_records,
		unrecognized_content_blocks
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sourceID, session.CWD, session.Model, session.ReasoningEffort,
		session.AgentKind, session.LineageKey, session.ParentLineageKey,
		session.SpawnStatus, session.UnrecognizedRecords,
		session.UnrecognizedContentBlocks,
	)
	if err != nil {
		return fmt.Errorf("insert indexed session: %w", err)
	}
	sessionID, err := result.LastInsertId()
	if err != nil {
		return fmt.Errorf("resolve indexed session ID: %w", err)
	}
	statement, err := tx.PrepareContext(ctx, `INSERT INTO events(
		session_id, sequence, occurred_at_ns, kind, tool_name, family, shape, read_search,
		nested_tool_context,
		first_family, last_family, tool_round, call_occurred_at_ns, failed,
		refusal, truncated, output_bytes, failure_reason, failure_context, input_tokens,
		cached_input_tokens, uncached_input_tokens, output_tokens,
		reasoning_tokens, total_tokens, context_tokens, context_window_tokens, compaction_trigger, turn_trigger, unblocked, provider_cost_usd,
		provider_api_duration_ms, provider_tool_duration_ms, selector_digests,
		owned_operations,
		bypassed_operations, owned_flags, owned_flag_tools, operation_task,
		operation_attribution_ambiguous,
		operation_continues, targets, guidance_artifacts, inline_bytes, inline_file_edit, concurrent_batch,
		concurrent_batch_size,
		diagnostic_json, working_directories, in_repository_scope, guidance_read_succeeded
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare indexed session events: %w", err)
	}
	defer statement.Close()
	for _, event := range session.Events {
		selectorDigests, err := json.Marshal(event.SelectorDigests)
		if err != nil {
			return fmt.Errorf("encode selector digests: %w", err)
		}
		ownedOperations, err := json.Marshal(event.OwnedOperations)
		if err != nil {
			return fmt.Errorf("encode owned operations: %w", err)
		}
		bypassedOperations, err := json.Marshal(event.BypassedOperations)
		if err != nil {
			return fmt.Errorf("encode bypassed operations: %w", err)
		}
		ownedFlags, err := json.Marshal(event.OwnedFlags)
		if err != nil {
			return fmt.Errorf("encode owned flags: %w", err)
		}
		ownedFlagScopes, err := json.Marshal(event.OwnedFlagScopes)
		if err != nil {
			return fmt.Errorf("encode owned flag scopes: %w", err)
		}
		targets, err := json.Marshal(event.Targets)
		if err != nil {
			return fmt.Errorf("encode repository targets: %w", err)
		}
		guidanceArtifacts, err := json.Marshal(event.GuidanceArtifacts)
		if err != nil {
			return fmt.Errorf("encode guidance artifacts: %w", err)
		}
		workingDirectories, err := json.Marshal(event.WorkingDirectories)
		if err != nil {
			return fmt.Errorf("encode working directories: %w", err)
		}
		callOccurredAt := int64(0)
		if !event.CallOccurredAt.IsZero() {
			callOccurredAt = event.CallOccurredAt.UnixNano()
		}
		diagnosticJSON := ""
		if event.Diagnostic != nil {
			raw, err := json.Marshal(event.Diagnostic)
			if err != nil {
				return fmt.Errorf("encode diagnostic failure: %w", err)
			}
			diagnosticJSON = string(raw)
		}
		if _, err := statement.ExecContext(
			ctx,
			sessionID,
			event.Sequence,
			event.OccurredAt.UnixNano(),
			event.Kind,
			event.ToolName,
			event.Family,
			event.Shape,
			boolInt(event.ReadSearch),
			event.NestedToolContext,
			event.FirstFamily,
			event.LastFamily,
			event.ToolRound,
			callOccurredAt,
			boolInt(event.Failed),
			knownToolRefusal(event.Refusal),
			boolInt(event.Truncated),
			event.OutputBytes,
			event.FailureReason,
			event.FailureContext,
			event.Tokens.InputTokens,
			event.Tokens.CachedInputTokens,
			event.Tokens.UncachedInputTokens,
			event.Tokens.OutputTokens,
			event.Tokens.ReasoningTokens,
			event.Tokens.TotalTokens,
			event.ContextTokens,
			event.ContextWindowTokens,
			normalizedCompactionTrigger(event.CompactionTrigger),
			turnTriggerColumn(event),
			boolInt(event.Unblocked),
			event.Cost.CostUSD,
			event.Cost.APIDurationMs,
			event.Cost.ToolDurationMs,
			string(selectorDigests),
			string(ownedOperations),
			string(bypassedOperations),
			string(ownedFlags),
			string(ownedFlagScopes),
			event.OperationTask,
			boolInt(event.OperationAttributionAmbiguous),
			boolInt(event.OperationContinues),
			string(targets),
			string(guidanceArtifacts),
			event.InlineBytes,
			boolInt(event.InlineFileEdit),
			boolInt(event.ConcurrentBatch),
			event.ConcurrentBatchSize,
			diagnosticJSON,
			string(workingDirectories),
			boolInt(event.InRepositoryScope),
			boolInt(event.GuidanceReadSucceeded),
		); err != nil {
			return fmt.Errorf("insert indexed session event: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit indexed session: %w", err)
	}
	return nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// turnTriggerColumn keeps the index to the fixed trigger vocabulary, whatever
// an adapter set.
func turnTriggerColumn(event normalizedSessionEvent) string {
	if event.Kind != sessionEventTurnStart {
		return ""
	}
	return normalizedTurnTrigger(event.TurnTrigger)
}
