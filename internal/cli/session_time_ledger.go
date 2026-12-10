package cli

import (
	"sort"
	"time"
)

// The time ledger accounts for every second of a session's analyzed span:
// from its first to its last in-scope event inside the window. Each gap
// between consecutive events goes to exactly one bucket, so the buckets
// always sum to the span:
//
//   - away: the gap is longer than sessionAwayGap, whatever else held;
//   - otherRepository: the session's foreground work was in another
//     repository when the gap began; out-of-scope events still bound gaps;
//   - tool: a foreground tool call of this repository was running: a
//     recorded result's call-to-result interval, also when the result came
//     after the window. A background task's notification spans no time, and
//     a call with no recorded result is no tool time. A gap a call covers in
//     part is split, and the rest is charged as below;
//   - waiting[trigger]: the session was idle (no turn under way) and the gap
//     ends at a turn opener, charged to what opened the turn (a person, a CI
//     event, a background task, ...);
//   - model: a turn was under way and no tool was running, which includes
//     the model's response time and harness overhead;
//   - waiting[unclassified]: the session was idle and the gap ends at an
//     event that is no turn opener, such as a provider with no turn markers.
//     A tool call after such a gap resumes the turn. A window opens mid-turn
//     unless a completion came after the last opener or tool call before it.
//
// A tool interval also holds any time a call waited for a person's approval.

// ponytail: a call counts only through its recorded result, so the tail of
// a live or cut-off transcript, where a call is still running, is model time.
// Infer open calls if that tail shows up as a real gap; earlier attempts had
// to reconcile concurrent calls, background notifications and new turns.

// ponytail: one fixed away threshold. Make it a repository setting when a
// team's routine wait (a slow CI queue, say) passes an hour.
const sessionAwayGap = time.Hour

type sessionTimeLedger struct {
	events []timeLedgerEvent
	// late holds this repository's calls that started by the window's end
	// but returned after it; they are tool time up to the span's end.
	late []timeInterval
	// idleAtStart: before the window, a completion came after the last
	// opener or tool call, so the window opens with no turn under way.
	// markerAt is that latest marker's time; replayed older history never
	// overrides it.
	idleAtStart bool
	markerAt    time.Time
}

type timeLedgerEvent struct {
	at      time.Time
	callAt  time.Time
	kind    string
	trigger string
	// inScope: the event belongs to this repository. foreground: the
	// session's foreground work is in this repository after the event.
	inScope    bool
	foreground bool
	unblocked  bool
}

// observe records an in-window event: inScope says whether the event belongs
// to the analyzed repository, foreground whether the session's foreground
// context is in it afterwards.
func (ledger *sessionTimeLedger) observe(event normalizedSessionEvent, inScope, foreground bool) {
	ledger.events = append(ledger.events, timeLedgerEvent{
		at: event.OccurredAt, callAt: event.CallOccurredAt, kind: event.Kind, trigger: event.TurnTrigger,
		inScope: inScope, foreground: foreground, unblocked: event.Unblocked,
	})
}

// observeBeforeWindow keeps the lifecycle state an event before the window
// leaves behind, without adding it to the span.
func (ledger *sessionTimeLedger) observeBeforeWindow(event normalizedSessionEvent) {
	if event.OccurredAt.Before(ledger.markerAt) {
		return
	}
	switch event.Kind {
	case sessionEventComplete:
		ledger.idleAtStart, ledger.markerAt = true, event.OccurredAt
	case sessionEventTurnStart, sessionEventToolCall:
		ledger.idleAtStart, ledger.markerAt = false, event.OccurredAt
	}
}

// observeLateResult records an in-scope tool result that arrived after the
// window ended, for a call made before then.
func (ledger *sessionTimeLedger) observeLateResult(event normalizedSessionEvent) {
	if !event.Unblocked && !event.CallOccurredAt.IsZero() && event.CallOccurredAt.Before(event.OccurredAt) {
		ledger.late = append(ledger.late, timeInterval{start: event.CallOccurredAt, end: event.OccurredAt})
	}
}

func (ledger sessionTimeLedger) observedInScope() bool {
	for _, event := range ledger.events {
		if event.inScope {
			return true
		}
	}
	return false
}

// sessionTimeAccount is one session's ledger, in exact durations.
type sessionTimeAccount struct {
	Span            time.Duration
	Model           time.Duration
	Tool            time.Duration
	OtherRepository time.Duration
	Away            time.Duration
	Waiting         map[string]time.Duration
	// Turns counts turn openers by trigger; TurnWaits holds the idle wait
	// before each one that was charged to waiting.
	Turns     map[string]int
	TurnWaits map[string][]time.Duration
}

func (ledger sessionTimeLedger) account() sessionTimeAccount {
	account := sessionTimeAccount{
		Waiting: map[string]time.Duration{}, Turns: map[string]int{}, TurnWaits: map[string][]time.Duration{},
	}
	events := ledger.events
	sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
	var first, last time.Time
	for _, event := range events {
		if !event.inScope {
			continue
		}
		if first.IsZero() {
			first = event.at
		}
		last = event.at
	}
	if first.IsZero() {
		return account
	}
	account.Span = last.Sub(first)
	tools := foregroundToolIntervals(events, ledger.late, first)
	nextTool := 0
	// A window opens mid-turn unless a completion came last before it.
	active := !ledger.idleAtStart
	for i, event := range events {
		switch event.kind {
		case sessionEventTurnStart:
			active = true
			if event.inScope && !event.at.Before(first) {
				account.Turns[normalizedTurnTrigger(event.trigger)]++
			}
		case sessionEventComplete:
			active = false
		case sessionEventToolCall:
			// Agent work after a completion resumes a turn even when the
			// provider marks no opener; the idle gap before it stays
			// unclassified.
			active = true
		}
		if i == len(events)-1 {
			break
		}
		next := events[i+1]
		gap := next.at.Sub(event.at)
		if gap <= 0 || event.at.Before(first) || next.at.After(last) {
			continue
		}
		switch {
		case gap > sessionAwayGap:
			account.Away += gap
			continue
		case !event.foreground:
			account.OtherRepository += gap
			continue
		}
		// The part of the gap a tool call covered is tool time; the rest is
		// charged as below.
		for nextTool < len(tools) && !tools[nextTool].end.After(event.at) {
			nextTool++
		}
		for j := nextTool; j < len(tools) && tools[j].start.Before(next.at); j++ {
			start, end := tools[j].start, tools[j].end
			if start.Before(event.at) {
				start = event.at
			}
			if end.After(next.at) {
				end = next.at
			}
			account.Tool += end.Sub(start)
			gap -= end.Sub(start)
		}
		if gap <= 0 {
			continue
		}
		switch {
		case next.kind == sessionEventTurnStart && !active:
			trigger := normalizedTurnTrigger(next.trigger)
			account.Waiting[trigger] += gap
			account.TurnWaits[trigger] = append(account.TurnWaits[trigger], gap)
		case active:
			account.Model += gap
		default:
			account.Waiting[turnTriggerUnclassified] += gap
		}
	}
	return account
}

// foregroundToolIntervals merges the call-to-result intervals of this
// repository's tool results, including late ones, clipped to start at the
// span, into sorted disjoint intervals.
func foregroundToolIntervals(events []timeLedgerEvent, late []timeInterval, first time.Time) []timeInterval {
	intervals := make([]timeInterval, 0, len(late))
	for _, interval := range late {
		if interval.start.Before(first) {
			interval.start = first
		}
		if interval.start.Before(interval.end) {
			intervals = append(intervals, interval)
		}
	}
	for _, event := range events {
		if !event.inScope || event.kind != sessionEventToolOutput || event.unblocked ||
			event.callAt.IsZero() || !event.callAt.Before(event.at) {
			continue
		}
		start := event.callAt
		if start.Before(first) {
			start = first
		}
		intervals = append(intervals, timeInterval{start: start, end: event.at})
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].start.Before(intervals[j].start) })
	merged := intervals[:0]
	for _, interval := range intervals {
		if n := len(merged); n > 0 && !interval.start.After(merged[n-1].end) {
			if interval.end.After(merged[n-1].end) {
				merged[n-1].end = interval.end
			}
			continue
		}
		merged = append(merged, interval)
	}
	return merged
}

// timeLedgerMetrics aggregates session ledgers. Bucket seconds are rounded
// so that they always sum to spanSeconds.
type timeLedgerMetrics struct {
	Sessions               int                          `json:"sessions"`
	AwayThresholdSeconds   int64                        `json:"awayThresholdSeconds"`
	SpanSeconds            int64                        `json:"spanSeconds"`
	ModelSeconds           int64                        `json:"modelSeconds"`
	ToolSeconds            int64                        `json:"toolSeconds"`
	OtherRepositorySeconds int64                        `json:"otherRepositorySeconds"`
	WaitingSeconds         map[string]int64             `json:"waitingSeconds,omitempty"`
	AwaySeconds            int64                        `json:"awaySeconds"`
	TurnOpeners            map[string]turnOpenerMetrics `json:"turnOpeners,omitempty"`
	total                  sessionTimeAccount
}

type turnOpenerMetrics struct {
	Turns       int                 `json:"turns"`
	WaitSeconds outcomeDistribution `json:"waitSeconds,omitzero"`
}

func (metrics *timeLedgerMetrics) add(account sessionTimeAccount) {
	if metrics.total.Waiting == nil {
		metrics.total = sessionTimeAccount{
			Waiting: map[string]time.Duration{}, Turns: map[string]int{}, TurnWaits: map[string][]time.Duration{},
		}
	}
	metrics.Sessions++
	metrics.total.Span += account.Span
	metrics.total.Model += account.Model
	metrics.total.Tool += account.Tool
	metrics.total.OtherRepository += account.OtherRepository
	metrics.total.Away += account.Away
	for trigger, wait := range account.Waiting {
		metrics.total.Waiting[trigger] += wait
	}
	for trigger, turns := range account.Turns {
		metrics.total.Turns[trigger] += turns
	}
	for trigger, waits := range account.TurnWaits {
		metrics.total.TurnWaits[trigger] = append(metrics.total.TurnWaits[trigger], waits...)
	}
}

// finish fills the reported seconds and wait distributions from the exact
// running totals.
func (metrics *timeLedgerMetrics) finish() {
	if metrics.Sessions == 0 {
		return
	}
	seconds := func(duration time.Duration) int64 { return int64(duration.Round(time.Second) / time.Second) }
	metrics.AwayThresholdSeconds = seconds(sessionAwayGap)
	metrics.SpanSeconds = seconds(metrics.total.Span)
	triggers := make([]string, 0, len(metrics.total.Waiting))
	for trigger, wait := range metrics.total.Waiting {
		if wait > 0 {
			triggers = append(triggers, trigger)
		}
	}
	sort.Strings(triggers)
	metrics.WaitingSeconds = map[string]int64{}
	waiting := make([]int64, len(triggers))
	buckets := []struct {
		duration time.Duration
		target   *int64
	}{
		{metrics.total.Model, &metrics.ModelSeconds},
		{metrics.total.Tool, &metrics.ToolSeconds},
		{metrics.total.OtherRepository, &metrics.OtherRepositorySeconds},
		{metrics.total.Away, &metrics.AwaySeconds},
	}
	for i, trigger := range triggers {
		buckets = append(buckets, struct {
			duration time.Duration
			target   *int64
		}{metrics.total.Waiting[trigger], &waiting[i]})
	}
	// Largest remainder: floor every bucket, then hand the seconds the span
	// still needs to the buckets with the largest remainders (ties in the
	// fixed order above), so the reported buckets sum to spanSeconds.
	order := make([]int, len(buckets))
	assigned := int64(0)
	for i, bucket := range buckets {
		*bucket.target = int64(bucket.duration / time.Second)
		assigned += *bucket.target
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		return buckets[order[i]].duration%time.Second > buckets[order[j]].duration%time.Second
	})
	for _, i := range order {
		if assigned >= metrics.SpanSeconds {
			break
		}
		if buckets[i].duration%time.Second > 0 {
			*buckets[i].target++
			assigned++
		}
	}
	for i, trigger := range triggers {
		if waiting[i] > 0 {
			metrics.WaitingSeconds[trigger] = waiting[i]
		}
	}
	metrics.TurnOpeners = map[string]turnOpenerMetrics{}
	for trigger, turns := range metrics.total.Turns {
		waits := make([]int64, 0, len(metrics.total.TurnWaits[trigger]))
		for _, wait := range metrics.total.TurnWaits[trigger] {
			waits = append(waits, seconds(wait))
		}
		metrics.TurnOpeners[trigger] = turnOpenerMetrics{Turns: turns, WaitSeconds: summarizeOutcomeDistribution(waits)}
	}
}
