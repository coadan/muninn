package cli

import (
	"reflect"
	"testing"
	"time"
)

func ledgerFixtureTime(seconds int) time.Time {
	return time.Date(2026, 7, 24, 8, 0, 0, 0, time.UTC).Add(time.Duration(seconds) * time.Second)
}

func ledgerFixtureEvent(seconds int, kind string) normalizedSessionEvent {
	return normalizedSessionEvent{OccurredAt: ledgerFixtureTime(seconds), Kind: kind}
}

func ledgerFixtureTurn(seconds int, trigger string) normalizedSessionEvent {
	event := ledgerFixtureEvent(seconds, sessionEventTurnStart)
	event.TurnTrigger = trigger
	return event
}

func ledgerFixtureResult(callSeconds, seconds int) normalizedSessionEvent {
	event := ledgerFixtureEvent(seconds, sessionEventToolOutput)
	event.CallOccurredAt = ledgerFixtureTime(callSeconds)
	return event
}

// A worked session: a person's turn with one tool call, a CI wake-up five
// minutes later, and a prompt after two hours away.
//
//	0 person opens   10 token   20 call   80 result(call 20)   90 complete
//	390 ci-event opens   400 token   410 complete   7610 person opens   7620 complete
//
// model: 0-10, 10-20, 80-90, 390-400, 400-410, 7610-7620 = 60s
// tool: 20-80 = 60s; waiting ci-event: 90-390 = 300s; away: 410-7610 = 7200s
func TestTimeLedgerChargesEveryGapToOneBucket(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureTurn(0, turnTriggerPerson),
		ledgerFixtureEvent(10, sessionEventToken),
		ledgerFixtureEvent(20, sessionEventToolCall),
		ledgerFixtureResult(20, 80),
		ledgerFixtureEvent(90, sessionEventComplete),
		ledgerFixtureTurn(390, turnTriggerCIEvent),
		ledgerFixtureEvent(400, sessionEventToken),
		ledgerFixtureEvent(410, sessionEventComplete),
		ledgerFixtureTurn(7610, turnTriggerPerson),
		ledgerFixtureEvent(7620, sessionEventComplete),
	} {
		ledger.observe(event, true, true)
	}
	got := ledger.account()
	want := sessionTimeAccount{
		Span:      7620 * time.Second,
		Model:     60 * time.Second,
		Tool:      60 * time.Second,
		Away:      7200 * time.Second,
		Waiting:   map[string]time.Duration{turnTriggerCIEvent: 300 * time.Second},
		Turns:     map[string]int{turnTriggerPerson: 2, turnTriggerCIEvent: 1},
		TurnWaits: map[string][]time.Duration{turnTriggerCIEvent: {300 * time.Second}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("account=%#v\nwant   %#v", got, want)
	}
}

// Parallel calls count once; a background task's notification (call time
// equal to its own) spans no tool time; idle time that ends at an event
// which opens no turn stays unclassified; events out of order still sum to
// the span.
func TestTimeLedgerMergesParallelCallsAndKeepsUnmarkedIdleUnclassified(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureEvent(0, sessionEventToolCall),
		ledgerFixtureEvent(5, sessionEventToolCall),
		ledgerFixtureResult(5, 40),
		ledgerFixtureResult(0, 30),
		ledgerFixtureEvent(50, sessionEventComplete),
		ledgerFixtureResult(170, 170),
		ledgerFixtureEvent(200, sessionEventToolCall),
		ledgerFixtureResult(200, 210),
	} {
		ledger.observe(event, true, true)
	}
	got := ledger.account()
	// tool: 0-40 and 200-210 = 50s; model: 40-50 = 10s;
	// unclassified: 50-170 and 170-200 = 150s.
	if got.Span != 210*time.Second || got.Tool != 50*time.Second || got.Model != 10*time.Second ||
		got.Away != 0 || !reflect.DeepEqual(got.Waiting, map[string]time.Duration{turnTriggerUnclassified: 150 * time.Second}) {
		t.Fatalf("account=%#v", got)
	}
	if sum := got.Model + got.Tool + got.Away + got.Waiting[turnTriggerUnclassified]; sum != got.Span {
		t.Fatalf("buckets sum to %s, span %s", sum, got.Span)
	}
}

// Work in another repository is charged to otherRepository: its events
// bound the gaps but its tool calls are not this repository's tool time, and
// it neither starts nor ends the span.
//
//	0 call   10 result(call 0)   [20 call elsewhere   200 result elsewhere,
//	foreground elsewhere]   260 token here   270 complete   [400 call elsewhere]
func TestTimeLedgerChargesWorkElsewhereToOtherRepository(t *testing.T) {
	ledger := sessionTimeLedger{}
	ledger.observe(ledgerFixtureEvent(0, sessionEventToolCall), true, true)
	ledger.observe(ledgerFixtureResult(0, 10), true, true)
	ledger.observe(ledgerFixtureEvent(20, sessionEventToolCall), false, false)
	ledger.observe(ledgerFixtureResult(20, 200), false, false)
	ledger.observe(ledgerFixtureEvent(260, sessionEventToken), true, true)
	ledger.observe(ledgerFixtureEvent(270, sessionEventComplete), true, true)
	ledger.observe(ledgerFixtureEvent(400, sessionEventToolCall), false, false)
	got := ledger.account()
	// tool 0-10; model 10-20 and 260-270; elsewhere 20-200 and 200-260.
	if got.Span != 270*time.Second || got.Tool != 10*time.Second || got.Model != 20*time.Second ||
		got.OtherRepository != 240*time.Second || len(got.Waiting) != 0 || got.Away != 0 {
		t.Fatalf("account=%#v", got)
	}
	empty := sessionTimeLedger{}
	empty.observe(ledgerFixtureEvent(0, sessionEventToolCall), false, false)
	if empty.observedInScope() || empty.account().Span != 0 {
		t.Fatal("a session with no in-scope event has a ledger")
	}
}

// Turn openers reach only the ledger: the session's task accounting and
// bounds stay as they were without them.
func TestSessionRecordFeedsTurnOpenersOnlyToTheLedger(t *testing.T) {
	root := t.TempDir()
	events := []normalizedSessionEvent{
		ledgerFixtureEvent(10, sessionEventToken),
		ledgerFixtureEvent(20, sessionEventComplete),
		ledgerFixtureEvent(140, sessionEventToken),
		ledgerFixtureEvent(150, sessionEventComplete),
	}
	withTurns := []normalizedSessionEvent{
		ledgerFixtureTurn(0, turnTriggerPerson), events[0], events[1],
		ledgerFixtureTurn(130, turnTriggerBackgroundTask), events[2], events[3],
	}
	since, until := ledgerFixtureTime(-60), ledgerFixtureTime(600)
	build := func(events []normalizedSessionEvent) codexSessionRecord {
		t.Helper()
		for i := range events {
			events[i].Sequence = i + 1
		}
		record, err := sessionRecordFromNormalized(
			normalizedSession{Provider: "codex", CWD: root, Events: events}, root, since, until, ownershipCatalog{},
		)
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	plain, marked := build(events), build(withTurns)
	if !reflect.DeepEqual(plain.TaskEpisodes, marked.TaskEpisodes) ||
		!plain.StartedAt.Equal(marked.StartedAt) || !plain.EndedAt.Equal(marked.EndedAt) {
		t.Fatalf("turn openers changed task accounting:\nplain=%#v\nmarked=%#v", plain.TaskEpisodes, marked.TaskEpisodes)
	}
	// 0-20 model (the person's turn), 20-130 waiting for the background
	// task, 130-150 model.
	want := sessionTimeAccount{
		Span: 150 * time.Second, Model: 40 * time.Second,
		Waiting:   map[string]time.Duration{turnTriggerBackgroundTask: 110 * time.Second},
		Turns:     map[string]int{turnTriggerPerson: 1, turnTriggerBackgroundTask: 1},
		TurnWaits: map[string][]time.Duration{turnTriggerBackgroundTask: {110 * time.Second}},
	}
	if !marked.TimeLedgerObserved || !reflect.DeepEqual(marked.TimeAccount, want) {
		t.Fatalf("ledger=%#v\nwant  %#v", marked.TimeAccount, want)
	}
}

func TestTimeLedgerMetricsReportRoundedTotalsAndWaitDistributions(t *testing.T) {
	metrics := timeLedgerMetrics{}
	metrics.add(sessionTimeAccount{
		Span: 100 * time.Second, Model: 40 * time.Second, Tool: 20 * time.Second,
		Waiting:   map[string]time.Duration{turnTriggerPerson: 40 * time.Second},
		Turns:     map[string]int{turnTriggerPerson: 2},
		TurnWaits: map[string][]time.Duration{turnTriggerPerson: {40 * time.Second}},
	})
	metrics.add(sessionTimeAccount{
		Span: 4000 * time.Second, Model: 200 * time.Second, Away: 3800 * time.Second,
		Turns: map[string]int{turnTriggerPerson: 1},
	})
	metrics.finish()
	if metrics.Sessions != 2 || metrics.AwayThresholdSeconds != 3600 || metrics.SpanSeconds != 4100 ||
		metrics.ModelSeconds != 240 || metrics.ToolSeconds != 20 || metrics.AwaySeconds != 3800 ||
		!reflect.DeepEqual(metrics.WaitingSeconds, map[string]int64{turnTriggerPerson: 40}) {
		t.Fatalf("metrics=%#v", metrics)
	}
	opener := metrics.TurnOpeners[turnTriggerPerson]
	if opener.Turns != 3 || opener.WaitSeconds != (outcomeDistribution{Count: 1, P50: 40, P75: 40, P90: 40, Max: 40}) {
		t.Fatalf("person opener=%#v", opener)
	}
}

// A provider without turn markers: after a completion, the idle gap before
// resumed agent work is unclassified, and the work itself is a turn again.
//
//	0 token   10 complete   100 call   130 result(call 100)   150 token
func TestTimeLedgerResumesTheTurnWhenUnmarkedWorkFollowsACompletion(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureEvent(0, sessionEventToken),
		ledgerFixtureEvent(10, sessionEventComplete),
		ledgerFixtureEvent(100, sessionEventToolCall),
		ledgerFixtureResult(100, 130),
		ledgerFixtureEvent(150, sessionEventToken),
	} {
		ledger.observe(event, true, true)
	}
	got := ledger.account()
	// model 0-10 and 130-150; unclassified 10-100; tool 100-130.
	if got.Model != 30*time.Second || got.Tool != 30*time.Second ||
		!reflect.DeepEqual(got.Waiting, map[string]time.Duration{turnTriggerUnclassified: 90 * time.Second}) {
		t.Fatalf("account=%#v", got)
	}
}

func TestTimeLedgerMetricsRoundBucketsToSumToTheSpan(t *testing.T) {
	metrics := timeLedgerMetrics{}
	metrics.add(sessionTimeAccount{
		Span: 1200 * time.Millisecond, Model: 600 * time.Millisecond, Tool: 600 * time.Millisecond,
	})
	metrics.add(sessionTimeAccount{
		Span: 2700 * time.Millisecond, Model: 900 * time.Millisecond,
		Waiting: map[string]time.Duration{turnTriggerPerson: 900 * time.Millisecond, turnTriggerCIEvent: 900 * time.Millisecond},
	})
	metrics.finish()
	// Exact: span 3.9s, model 1.5s, tool 0.6s, person 0.9s, ci-event 0.9s.
	// Span rounds to 4; floors give model 1; the three seconds left go to the
	// largest remainders (0.9 ci-event, 0.9 person, then 0.6 tool before
	// model's 0.5).
	sum := metrics.ModelSeconds + metrics.ToolSeconds + metrics.OtherRepositorySeconds + metrics.AwaySeconds
	for _, seconds := range metrics.WaitingSeconds {
		sum += seconds
	}
	if metrics.SpanSeconds != 4 || sum != 4 || metrics.ModelSeconds != 1 || metrics.ToolSeconds != 1 ||
		!reflect.DeepEqual(metrics.WaitingSeconds, map[string]int64{turnTriggerPerson: 1, turnTriggerCIEvent: 1}) {
		t.Fatalf("metrics=%#v sum=%d", metrics, sum)
	}
}

// A provider can report a call's execution start after its call event
// (Antigravity's created-at time). Only the part of a gap the call covered is
// tool time.
//
//	0 token   5 call event   20 result(executed from 10)   30 token
func TestTimeLedgerSplitsAGapACallCoversInPart(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureEvent(0, sessionEventToken),
		ledgerFixtureEvent(5, sessionEventToolCall),
		ledgerFixtureResult(10, 20),
		ledgerFixtureEvent(30, sessionEventToken),
	} {
		ledger.observe(event, true, true)
	}
	got := ledger.account()
	// model 0-5, 5-10 and 20-30; tool 10-20.
	if got.Span != 30*time.Second || got.Tool != 10*time.Second || got.Model != 20*time.Second || len(got.Waiting) != 0 {
		t.Fatalf("account=%#v", got)
	}
}

// A message that arrives while a turn is under way (a queued prompt or CI
// event) opens a turn, but the session was not idle before it.
//
//	0 turn   10 token   20 CI opener   30 complete
func TestTimeLedgerChargesNoWaitBeforeAnOpenerThatArrivesMidTurn(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureTurn(0, turnTriggerPerson),
		ledgerFixtureEvent(10, sessionEventToken),
		ledgerFixtureTurn(20, turnTriggerCIEvent),
		ledgerFixtureEvent(30, sessionEventComplete),
	} {
		ledger.observe(event, true, true)
	}
	got := ledger.account()
	if got.Model != 30*time.Second || len(got.Waiting) != 0 || len(got.TurnWaits) != 0 || got.Turns[turnTriggerCIEvent] != 1 {
		t.Fatalf("account=%#v", got)
	}
}

// A background task's notification can keep its launch as call time
// (Antigravity); the agent was not waiting on it, so it spans no tool time.
//
//	0 launch A   1 A backgrounded (result)   10 call B   20 A's notification   40 token
func TestTimeLedgerIgnoresBackgroundNotificationsForToolTime(t *testing.T) {
	notification := ledgerFixtureResult(0, 20)
	notification.Unblocked = true
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureTurn(0, turnTriggerPerson),
		ledgerFixtureEvent(0, sessionEventToolCall),
		ledgerFixtureResult(0, 1),
		ledgerFixtureEvent(10, sessionEventToolCall),
		notification,
		ledgerFixtureEvent(40, sessionEventToken),
	} {
		ledger.observe(event, true, true)
	}
	// tool 0-1 (A until backgrounded); B has no result yet.
	if got := ledger.account(); got.Tool != 1*time.Second || got.Model != 39*time.Second {
		t.Fatalf("account=%#v", got)
	}
}

// A call counts as tool time only through its recorded result; a call with
// none (interrupted, or still running in a live transcript) is not.
//
//	0 turn   10 call   100 turn   110 token
func TestTimeLedgerCountsNoToolTimeForACallWithoutAResult(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureTurn(0, turnTriggerPerson),
		ledgerFixtureEvent(10, sessionEventToolCall),
		ledgerFixtureTurn(100, turnTriggerPerson),
		ledgerFixtureEvent(110, sessionEventToken),
	} {
		ledger.observe(event, true, true)
	}
	// No completion before the opener, so 10-100 is the turn's model time.
	if got := ledger.account(); got.Tool != 0 || got.Model != 110*time.Second {
		t.Fatalf("account=%#v", got)
	}
}

// A result after the window that reports a later execution start answers the
// call; only its reported execution is tool time.
//
//	0 token   5 call   15 token = window end   [20 result, executed from 10]
func TestTimeLedgerLetsALateResultAnswerItsCall(t *testing.T) {
	ledger := sessionTimeLedger{}
	for _, event := range []normalizedSessionEvent{
		ledgerFixtureEvent(0, sessionEventToken),
		ledgerFixtureEvent(5, sessionEventToolCall),
		ledgerFixtureEvent(15, sessionEventToken),
	} {
		ledger.observe(event, true, true)
	}
	ledger.observeLateResult(ledgerFixtureResult(10, 20))
	if got := ledger.account(); got.Tool != 5*time.Second || got.Model != 10*time.Second {
		t.Fatalf("account=%#v", got)
	}
}
