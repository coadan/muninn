package cli

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type deliveryReworkMetrics struct {
	Deliveries                      int                              `json:"deliveries"`
	DeliveriesWithPreTests          int                              `json:"deliveriesWithPreTests"`
	DeliveriesWithPreReview         int                              `json:"deliveriesWithPreReview"`
	PostDeliveryReviewChecks        int                              `json:"postDeliveryReviewChecks"`
	ReviewToEditCycles              int                              `json:"reviewToEditCycles"`
	DeliveriesWithRework            int                              `json:"deliveriesWithRework"`
	ReworkedDeliveriesWithPreTests  int                              `json:"reworkedDeliveriesWithPreTests"`
	ReworkedDeliveriesWithPreReview int                              `json:"reworkedDeliveriesWithPreReview"`
	PostDeliveryEditCalls           int                              `json:"postDeliveryEditCalls"`
	ReviewOutputBytes               int64                            `json:"reviewOutputBytes"`
	Sessions                        int                              `json:"sessions"`
	ReworkLevers                    map[string]int                   `json:"reworkLevers,omitempty"`
	ReworkScopes                    map[string]int                   `json:"reworkScopes,omitempty"`
	ReworkTargets                   map[string]int                   `json:"reworkTargets,omitempty"`
	Cohorts                         map[string]deliveryCohortMetrics `json:"cohorts,omitempty"`
	VerificationChecks              map[string]verificationMetrics   `json:"verificationChecks,omitempty"`
}

type deliveryCohortMetrics struct {
	Deliveries                      int                            `json:"deliveries"`
	DeliveriesWithPreTests          int                            `json:"deliveriesWithPreTests"`
	DeliveriesWithPreReview         int                            `json:"deliveriesWithPreReview"`
	DeliveriesWithRework            int                            `json:"deliveriesWithRework"`
	ReworkedDeliveriesWithPreTests  int                            `json:"reworkedDeliveriesWithPreTests"`
	ReworkedDeliveriesWithPreReview int                            `json:"reworkedDeliveriesWithPreReview"`
	ReviewToEditCycles              int                            `json:"reviewToEditCycles"`
	VerificationChecks              map[string]verificationMetrics `json:"verificationChecks,omitempty"`
}

type verificationMetrics struct {
	Deliveries            int `json:"deliveries"`
	DeliveriesWithRework  int `json:"deliveriesWithRework"`
	Runs                  int `json:"runs"`
	RepeatedRuns          int `json:"repeatedRuns"`
	FailedRuns            int `json:"failedRuns"`
	FailFixPassDeliveries int `json:"failFixPassDeliveries"`
}

type downstreamQualityMetrics struct {
	Deliveries                        int                                `json:"deliveries"`
	DeliveriesWithPreTests            int                                `json:"deliveriesWithPreTests"`
	DeliveriesWithFailure             int                                `json:"deliveriesWithFailure"`
	FailedDeliveriesWithPreTests      int                                `json:"failedDeliveriesWithPreTests"`
	FailureRuns                       int                                `json:"failureRuns"`
	FollowUpEditCycles                int                                `json:"followUpEditCycles"`
	RedeliveryAttempts                int                                `json:"redeliveryAttempts"`
	RecoveredDeliveries               int                                `json:"recoveredDeliveries"`
	Reverts                           int                                `json:"reverts"`
	Sessions                          int                                `json:"sessions"`
	FailureSessions                   int                                `json:"failureSessions"`
	FailureChecks                     map[string]int                     `json:"failureChecks,omitempty"`
	FailureTargets                    map[string]int                     `json:"failureTargets,omitempty"`
	FollowUpTargets                   map[string]int                     `json:"followUpTargets,omitempty"`
	RevertTargets                     map[string]int                     `json:"revertTargets,omitempty"`
	PreDeliveryChecks                 map[string]downstreamCheckMetrics  `json:"preDeliveryChecks,omitempty"`
	Cohorts                           map[string]downstreamCohortMetrics `json:"cohorts,omitempty"`
	TimeToFailureSeconds              outcomeDistribution                `json:"timeToFailureSeconds"`
	TimeToRecoverySeconds             outcomeDistribution                `json:"timeToRecoverySeconds"`
	timeToFailureSecondsObservations  []int64
	timeToRecoverySecondsObservations []int64
}

type downstreamCheckMetrics struct {
	Deliveries            int `json:"deliveries"`
	DeliveriesWithFailure int `json:"deliveriesWithFailure"`
}

type downstreamCohortMetrics struct {
	Deliveries                   int `json:"deliveries"`
	DeliveriesWithPreTests       int `json:"deliveriesWithPreTests"`
	DeliveriesWithFailure        int `json:"deliveriesWithFailure"`
	FailedDeliveriesWithPreTests int `json:"failedDeliveriesWithPreTests"`
	FailureRuns                  int `json:"failureRuns"`
	FollowUpEditCycles           int `json:"followUpEditCycles"`
	RedeliveryAttempts           int `json:"redeliveryAttempts"`
	RecoveredDeliveries          int `json:"recoveredDeliveries"`
	Reverts                      int `json:"reverts"`
}

type deliveryReworkTracker struct {
	metrics                  deliveryReworkMetrics
	delivered                bool
	deliveryHadRework        bool
	reviewAwaitingEdit       bool
	pendingEditCohorts       map[string]struct{}
	pendingEditTargets       map[string]struct{}
	testsAfterLatestEdit     bool
	reviewAfterLatestEdit    bool
	currentDeliveryPreTests  bool
	currentDeliveryPreReview bool
	currentDeliveryCohorts   map[string]struct{}
	currentDeliveryTargets   map[string]struct{}
	reworkedDeliveryCohorts  map[string]struct{}
	passedChecksAfterEdit    map[string]struct{}
	failedChecksAwaitingEdit map[string]struct{}
	repairCandidateChecks    map[string]struct{}
	repairedChecksAfterEdit  map[string]struct{}
	currentDeliveryChecks    map[string]struct{}
	checksRunAfterEdit       map[string]int
}

type downstreamQualityTracker struct {
	metrics                 downstreamQualityMetrics
	delivered               bool
	pendingEditCohorts      map[string]struct{}
	pendingEditTargets      map[string]struct{}
	testsAfterLatestEdit    bool
	passedChecksAfterEdit   map[string]struct{}
	currentDeliveryAt       time.Time
	currentDeliveryCohorts  map[string]struct{}
	currentDeliveryTargets  map[string]struct{}
	currentDeliveryPreTests bool
	currentDeliveryChecks   map[string]struct{}
	editSinceDelivery       bool
	currentDeliveryFailed   bool
	failureActive           bool
	failureAt               time.Time
	failureChecks           map[string]struct{}
	recoveryEditSeen        bool
	recoveryPassedChecks    map[string]struct{}
	recoveryCohorts         map[string]struct{}
}

func (tracker *downstreamQualityTracker) observe(event normalizedSessionEvent, operations []string) {
	if event.Kind == sessionEventToolCall && isEditTool(event.ToolName) {
		tracker.observeEdit(event)
		return
	}
	if event.Kind == sessionEventDelivery {
		tracker.observeDelivery(event)
		return
	}
	if event.Kind != sessionEventToolOutput || event.OperationContinues {
		return
	}
	if !event.Failed && revertOperation(event) {
		tracker.observeRevert(event)
		return
	}
	if checks := downstreamCheckIDs(event, operations); len(checks) > 0 {
		tracker.observeCheck(event, checks)
	}
	if !event.Failed && deliveryOperation(event, operations) {
		tracker.observeDelivery(event)
	}
}

func (tracker *downstreamQualityTracker) observeEdit(event normalizedSessionEvent) {
	if tracker.delivered {
		tracker.editSinceDelivery = true
	}
	matchedTargets := matchingTargets(event.Targets, tracker.currentDeliveryTargets)
	if tracker.failureActive && len(matchedTargets) > 0 {
		tracker.metrics.FollowUpEditCycles++
		incrementTargetCounts(&tracker.metrics.FollowUpTargets, matchedTargets)
		tracker.recoveryEditSeen = true
		tracker.recoveryPassedChecks = nil
		if tracker.recoveryCohorts == nil {
			tracker.recoveryCohorts = map[string]struct{}{}
		}
		for cohort := range eventTargetCohorts(matchedTargets) {
			tracker.recoveryCohorts[cohort] = struct{}{}
			metrics := tracker.cohort(cohort)
			metrics.FollowUpEditCycles++
			tracker.metrics.Cohorts[cohort] = metrics
		}
	}
	if tracker.pendingEditCohorts == nil {
		tracker.pendingEditCohorts = map[string]struct{}{}
	}
	for cohort := range eventTargetCohorts(event.Targets) {
		tracker.pendingEditCohorts[cohort] = struct{}{}
	}
	if tracker.pendingEditTargets == nil {
		tracker.pendingEditTargets = map[string]struct{}{}
	}
	for _, target := range event.Targets {
		tracker.pendingEditTargets[target] = struct{}{}
	}
	tracker.testsAfterLatestEdit = false
	tracker.passedChecksAfterEdit = nil
}

func (tracker *downstreamQualityTracker) observeCheck(event normalizedSessionEvent, checks []string) {
	if event.Failed {
		if tracker.delivered && (!tracker.editSinceDelivery || tracker.failureActive) {
			tracker.observeFailure(event, checks)
		}
		return
	}
	if len(tracker.pendingEditTargets) > 0 {
		tracker.testsAfterLatestEdit = true
		if tracker.passedChecksAfterEdit == nil {
			tracker.passedChecksAfterEdit = map[string]struct{}{}
		}
		for _, check := range checks {
			tracker.passedChecksAfterEdit[check] = struct{}{}
		}
	}
	if !tracker.failureActive || !tracker.recoveryEditSeen {
		return
	}
	if tracker.recoveryPassedChecks == nil {
		tracker.recoveryPassedChecks = map[string]struct{}{}
	}
	for _, check := range checks {
		if _, failed := tracker.failureChecks[check]; failed {
			tracker.recoveryPassedChecks[check] = struct{}{}
		}
	}
}

func (tracker *downstreamQualityTracker) observeFailure(event normalizedSessionEvent, checks []string) {
	tracker.metrics.FailureRuns++
	for _, check := range checks {
		if tracker.metrics.FailureChecks == nil {
			tracker.metrics.FailureChecks = map[string]int{}
		}
		tracker.metrics.FailureChecks[check]++
	}
	for cohort := range tracker.currentDeliveryCohorts {
		metrics := tracker.cohort(cohort)
		metrics.FailureRuns++
		tracker.metrics.Cohorts[cohort] = metrics
	}
	if !tracker.currentDeliveryFailed {
		tracker.currentDeliveryFailed = true
		tracker.metrics.DeliveriesWithFailure++
		incrementTargetCounts(
			&tracker.metrics.FailureTargets,
			stringSetValues(tracker.currentDeliveryTargets),
		)
		if tracker.currentDeliveryPreTests {
			tracker.metrics.FailedDeliveriesWithPreTests++
		}
		for check := range tracker.currentDeliveryChecks {
			metrics := tracker.preDeliveryCheck(check)
			metrics.DeliveriesWithFailure++
			tracker.metrics.PreDeliveryChecks[check] = metrics
		}
		for cohort := range tracker.currentDeliveryCohorts {
			metrics := tracker.cohort(cohort)
			metrics.DeliveriesWithFailure++
			if tracker.currentDeliveryPreTests {
				metrics.FailedDeliveriesWithPreTests++
			}
			tracker.metrics.Cohorts[cohort] = metrics
		}
		if !tracker.currentDeliveryAt.IsZero() && event.OccurredAt.After(tracker.currentDeliveryAt) {
			tracker.metrics.timeToFailureSecondsObservations = append(
				tracker.metrics.timeToFailureSecondsObservations,
				int64(event.OccurredAt.Sub(tracker.currentDeliveryAt).Seconds()),
			)
		}
	}
	if !tracker.failureActive {
		tracker.failureAt = event.OccurredAt
		tracker.failureChecks = map[string]struct{}{}
	}
	for _, check := range checks {
		tracker.failureChecks[check] = struct{}{}
	}
	tracker.failureActive = true
}

func (tracker *downstreamQualityTracker) observeRevert(event normalizedSessionEvent) {
	if !tracker.delivered || tracker.editSinceDelivery {
		return
	}
	tracker.metrics.Reverts++
	incrementTargetCounts(
		&tracker.metrics.RevertTargets,
		stringSetValues(tracker.currentDeliveryTargets),
	)
	for cohort := range tracker.currentDeliveryCohorts {
		metrics := tracker.cohort(cohort)
		metrics.Reverts++
		tracker.metrics.Cohorts[cohort] = metrics
	}
	if tracker.currentDeliveryFailed {
		return
	}
	tracker.currentDeliveryFailed = true
	tracker.metrics.DeliveriesWithFailure++
	incrementTargetCounts(
		&tracker.metrics.FailureTargets,
		stringSetValues(tracker.currentDeliveryTargets),
	)
	if tracker.currentDeliveryPreTests {
		tracker.metrics.FailedDeliveriesWithPreTests++
	}
	for check := range tracker.currentDeliveryChecks {
		metrics := tracker.preDeliveryCheck(check)
		metrics.DeliveriesWithFailure++
		tracker.metrics.PreDeliveryChecks[check] = metrics
	}
	for cohort := range tracker.currentDeliveryCohorts {
		metrics := tracker.cohort(cohort)
		metrics.DeliveriesWithFailure++
		if tracker.currentDeliveryPreTests {
			metrics.FailedDeliveriesWithPreTests++
		}
		tracker.metrics.Cohorts[cohort] = metrics
	}
	if !tracker.currentDeliveryAt.IsZero() && event.OccurredAt.After(tracker.currentDeliveryAt) {
		tracker.metrics.timeToFailureSecondsObservations = append(
			tracker.metrics.timeToFailureSecondsObservations,
			int64(event.OccurredAt.Sub(tracker.currentDeliveryAt).Seconds()),
		)
	}
}

func (tracker *downstreamQualityTracker) observeDelivery(event normalizedSessionEvent) {
	if len(tracker.pendingEditCohorts) == 0 {
		return
	}
	if tracker.failureActive && tracker.recoveryEditSeen {
		tracker.metrics.RedeliveryAttempts++
		for cohort := range tracker.recoveryCohorts {
			metrics := tracker.cohort(cohort)
			metrics.RedeliveryAttempts++
			tracker.metrics.Cohorts[cohort] = metrics
		}
		if setContainsAll(tracker.recoveryPassedChecks, tracker.failureChecks) {
			tracker.metrics.RecoveredDeliveries++
			for cohort := range tracker.recoveryCohorts {
				metrics := tracker.cohort(cohort)
				metrics.RecoveredDeliveries++
				tracker.metrics.Cohorts[cohort] = metrics
			}
			if !tracker.failureAt.IsZero() && event.OccurredAt.After(tracker.failureAt) {
				tracker.metrics.timeToRecoverySecondsObservations = append(
					tracker.metrics.timeToRecoverySecondsObservations,
					int64(event.OccurredAt.Sub(tracker.failureAt).Seconds()),
				)
			}
		}
	}

	tracker.metrics.Deliveries++
	if tracker.testsAfterLatestEdit {
		tracker.metrics.DeliveriesWithPreTests++
	}
	for cohort := range tracker.pendingEditCohorts {
		metrics := tracker.cohort(cohort)
		metrics.Deliveries++
		if tracker.testsAfterLatestEdit {
			metrics.DeliveriesWithPreTests++
		}
		tracker.metrics.Cohorts[cohort] = metrics
	}
	for check := range tracker.passedChecksAfterEdit {
		metrics := tracker.preDeliveryCheck(check)
		metrics.Deliveries++
		tracker.metrics.PreDeliveryChecks[check] = metrics
	}

	tracker.delivered = true
	tracker.currentDeliveryAt = event.OccurredAt
	tracker.currentDeliveryCohorts = cloneStringSet(tracker.pendingEditCohorts)
	tracker.currentDeliveryTargets = cloneStringSet(tracker.pendingEditTargets)
	tracker.currentDeliveryPreTests = tracker.testsAfterLatestEdit
	tracker.currentDeliveryChecks = cloneStringSet(tracker.passedChecksAfterEdit)
	tracker.pendingEditCohorts = nil
	tracker.pendingEditTargets = nil
	tracker.testsAfterLatestEdit = false
	tracker.passedChecksAfterEdit = nil
	tracker.editSinceDelivery = false
	tracker.currentDeliveryFailed = false
	tracker.failureActive = false
	tracker.failureAt = time.Time{}
	tracker.failureChecks = nil
	tracker.recoveryEditSeen = false
	tracker.recoveryPassedChecks = nil
	tracker.recoveryCohorts = nil
}

func (tracker *downstreamQualityTracker) cohort(name string) downstreamCohortMetrics {
	if tracker.metrics.Cohorts == nil {
		tracker.metrics.Cohorts = map[string]downstreamCohortMetrics{}
	}
	return tracker.metrics.Cohorts[name]
}

func (tracker *downstreamQualityTracker) preDeliveryCheck(name string) downstreamCheckMetrics {
	if tracker.metrics.PreDeliveryChecks == nil {
		tracker.metrics.PreDeliveryChecks = map[string]downstreamCheckMetrics{}
	}
	return tracker.metrics.PreDeliveryChecks[name]
}

func (tracker *deliveryReworkTracker) observe(event normalizedSessionEvent, operations []string) {
	if event.Kind == sessionEventToolCall && isEditTool(event.ToolName) {
		tracker.observeEdit(event)
		return
	}
	if event.Kind == sessionEventToolOutput && !event.OperationContinues &&
		len(tracker.pendingEditCohorts) > 0 &&
		testOperation(event, operations) {
		tracker.observeTest(event, operations)
	}
	if event.Kind == sessionEventToolOutput && !event.Failed && !event.OperationContinues &&
		len(tracker.pendingEditCohorts) > 0 {
		if reviewOperation(event, operations) {
			tracker.reviewAfterLatestEdit = true
		}
	}
	if completedDelivery(event, operations) {
		tracker.observeDelivery()
		return
	}
	if reviewStart(event, operations) {
		if tracker.delivered {
			tracker.metrics.PostDeliveryReviewChecks++
			tracker.reviewAwaitingEdit = true
		}
		return
	}
	if event.Kind == sessionEventToolOutput && tracker.delivered && reviewOperation(event, operations) {
		tracker.metrics.ReviewOutputBytes += event.OutputBytes
		return
	}
}

func (tracker *deliveryReworkTracker) observeEdit(event normalizedSessionEvent) {
	cohorts := eventTargetCohorts(event.Targets)
	if tracker.delivered && tracker.reviewAwaitingEdit {
		tracker.observeReviewDrivenEdit(event)
	}
	if tracker.pendingEditCohorts == nil {
		tracker.pendingEditCohorts = map[string]struct{}{}
	}
	for cohort := range cohorts {
		tracker.pendingEditCohorts[cohort] = struct{}{}
	}
	if tracker.pendingEditTargets == nil {
		tracker.pendingEditTargets = map[string]struct{}{}
	}
	for _, target := range event.Targets {
		tracker.pendingEditTargets[target] = struct{}{}
	}
	if tracker.repairCandidateChecks == nil {
		tracker.repairCandidateChecks = map[string]struct{}{}
	}
	for check := range tracker.failedChecksAwaitingEdit {
		tracker.repairCandidateChecks[check] = struct{}{}
	}
	tracker.failedChecksAwaitingEdit = nil
	tracker.testsAfterLatestEdit = false
	tracker.reviewAfterLatestEdit = false
	tracker.passedChecksAfterEdit = nil
	tracker.repairedChecksAfterEdit = nil
	tracker.checksRunAfterEdit = nil
}

func (tracker *deliveryReworkTracker) observeTest(event normalizedSessionEvent, operations []string) {
	checks := verificationCheckIDs(event, operations)
	for _, check := range checks {
		tracker.observeVerificationRun(check)
	}
	if event.Failed {
		if tracker.failedChecksAwaitingEdit == nil {
			tracker.failedChecksAwaitingEdit = map[string]struct{}{}
		}
		for _, check := range checks {
			tracker.failedChecksAwaitingEdit[check] = struct{}{}
			delete(tracker.repairCandidateChecks, check)
			delete(tracker.passedChecksAfterEdit, check)
			delete(tracker.repairedChecksAfterEdit, check)
			metrics := tracker.verification(check)
			metrics.FailedRuns++
			tracker.metrics.VerificationChecks[check] = metrics
			for cohort := range tracker.pendingEditCohorts {
				cohortMetrics := tracker.cohort(cohort)
				checkMetrics := cohortVerification(&cohortMetrics, check)
				checkMetrics.FailedRuns++
				cohortMetrics.VerificationChecks[check] = checkMetrics
				tracker.metrics.Cohorts[cohort] = cohortMetrics
			}
		}
		tracker.testsAfterLatestEdit = len(tracker.passedChecksAfterEdit) > 0
		return
	}
	tracker.testsAfterLatestEdit = true
	if tracker.passedChecksAfterEdit == nil {
		tracker.passedChecksAfterEdit = map[string]struct{}{}
	}
	if tracker.repairedChecksAfterEdit == nil {
		tracker.repairedChecksAfterEdit = map[string]struct{}{}
	}
	for _, check := range checks {
		tracker.passedChecksAfterEdit[check] = struct{}{}
		if _, repaired := tracker.repairCandidateChecks[check]; repaired {
			tracker.repairedChecksAfterEdit[check] = struct{}{}
		}
	}
}

func (tracker *deliveryReworkTracker) observeVerificationRun(check string) {
	if tracker.checksRunAfterEdit == nil {
		tracker.checksRunAfterEdit = map[string]int{}
	}
	repeated := tracker.checksRunAfterEdit[check] > 0
	tracker.checksRunAfterEdit[check]++

	metrics := tracker.verification(check)
	metrics.Runs++
	if repeated {
		metrics.RepeatedRuns++
	}
	tracker.metrics.VerificationChecks[check] = metrics
	for cohort := range tracker.pendingEditCohorts {
		cohortMetrics := tracker.cohort(cohort)
		checkMetrics := cohortVerification(&cohortMetrics, check)
		checkMetrics.Runs++
		if repeated {
			checkMetrics.RepeatedRuns++
		}
		cohortMetrics.VerificationChecks[check] = checkMetrics
		tracker.metrics.Cohorts[cohort] = cohortMetrics
	}
}

func (tracker *deliveryReworkTracker) observeDelivery() {
	tracker.metrics.Deliveries++
	if tracker.testsAfterLatestEdit {
		tracker.metrics.DeliveriesWithPreTests++
	}
	if tracker.reviewAfterLatestEdit {
		tracker.metrics.DeliveriesWithPreReview++
	}
	for cohort := range tracker.pendingEditCohorts {
		metrics := tracker.cohort(cohort)
		metrics.Deliveries++
		if tracker.testsAfterLatestEdit {
			metrics.DeliveriesWithPreTests++
		}
		if tracker.reviewAfterLatestEdit {
			metrics.DeliveriesWithPreReview++
		}
		for check := range tracker.passedChecksAfterEdit {
			checkMetrics := cohortVerification(&metrics, check)
			checkMetrics.Deliveries++
			if _, repaired := tracker.repairedChecksAfterEdit[check]; repaired {
				checkMetrics.FailFixPassDeliveries++
			}
			metrics.VerificationChecks[check] = checkMetrics
		}
		tracker.metrics.Cohorts[cohort] = metrics
	}
	for check := range tracker.passedChecksAfterEdit {
		metrics := tracker.verification(check)
		metrics.Deliveries++
		if _, repaired := tracker.repairedChecksAfterEdit[check]; repaired {
			metrics.FailFixPassDeliveries++
		}
		tracker.metrics.VerificationChecks[check] = metrics
	}
	tracker.delivered = true
	tracker.deliveryHadRework = false
	tracker.reviewAwaitingEdit = false
	tracker.currentDeliveryPreTests = tracker.testsAfterLatestEdit
	tracker.currentDeliveryPreReview = tracker.reviewAfterLatestEdit
	tracker.currentDeliveryCohorts = cloneStringSet(tracker.pendingEditCohorts)
	tracker.currentDeliveryTargets = cloneStringSet(tracker.pendingEditTargets)
	tracker.currentDeliveryChecks = cloneStringSet(tracker.passedChecksAfterEdit)
	tracker.reworkedDeliveryCohorts = map[string]struct{}{}
	tracker.pendingEditCohorts = nil
	tracker.pendingEditTargets = nil
	tracker.testsAfterLatestEdit = false
	tracker.reviewAfterLatestEdit = false
	tracker.passedChecksAfterEdit = nil
	tracker.failedChecksAwaitingEdit = nil
	tracker.repairCandidateChecks = nil
	tracker.repairedChecksAfterEdit = nil
	tracker.checksRunAfterEdit = nil
}

func (tracker *deliveryReworkTracker) observeReviewDrivenEdit(event normalizedSessionEvent) {
	matchedTargets := make([]string, 0, len(event.Targets))
	for _, target := range event.Targets {
		if _, delivered := tracker.currentDeliveryTargets[target]; delivered {
			matchedTargets = append(matchedTargets, target)
		}
	}
	tracker.reviewAwaitingEdit = false
	if len(matchedTargets) == 0 {
		return
	}
	cohorts := eventTargetCohorts(matchedTargets)
	tracker.metrics.PostDeliveryEditCalls++
	if tracker.metrics.ReworkLevers == nil {
		tracker.metrics.ReworkLevers = map[string]int{}
	}
	if tracker.metrics.ReworkScopes == nil {
		tracker.metrics.ReworkScopes = map[string]int{}
	}
	if tracker.metrics.ReworkTargets == nil {
		tracker.metrics.ReworkTargets = map[string]int{}
	}
	levers := map[string]struct{}{}
	scopes := map[string]struct{}{}
	for _, target := range matchedTargets {
		levers[reworkTargetLever(target)] = struct{}{}
		scopes[reworkTargetScope(target)] = struct{}{}
		tracker.metrics.ReworkTargets[target]++
	}
	if len(levers) == 0 {
		levers["unknown"] = struct{}{}
	}
	if len(scopes) == 0 {
		scopes["(unknown)"] = struct{}{}
	}
	for lever := range levers {
		tracker.metrics.ReworkLevers[lever]++
	}
	for scope := range scopes {
		tracker.metrics.ReworkScopes[scope]++
	}
	if !tracker.deliveryHadRework {
		tracker.metrics.DeliveriesWithRework++
		if tracker.currentDeliveryPreTests {
			tracker.metrics.ReworkedDeliveriesWithPreTests++
		}
		if tracker.currentDeliveryPreReview {
			tracker.metrics.ReworkedDeliveriesWithPreReview++
		}
		for check := range tracker.currentDeliveryChecks {
			metrics := tracker.verification(check)
			metrics.DeliveriesWithRework++
			tracker.metrics.VerificationChecks[check] = metrics
		}
		tracker.deliveryHadRework = true
	}
	for cohort := range cohorts {
		metrics := tracker.cohort(cohort)
		metrics.ReviewToEditCycles++
		_, belongedToDelivery := tracker.currentDeliveryCohorts[cohort]
		if _, seen := tracker.reworkedDeliveryCohorts[cohort]; belongedToDelivery && !seen {
			metrics.DeliveriesWithRework++
			if tracker.currentDeliveryPreTests {
				metrics.ReworkedDeliveriesWithPreTests++
			}
			if tracker.currentDeliveryPreReview {
				metrics.ReworkedDeliveriesWithPreReview++
			}
			for check := range tracker.currentDeliveryChecks {
				checkMetrics := cohortVerification(&metrics, check)
				checkMetrics.DeliveriesWithRework++
				metrics.VerificationChecks[check] = checkMetrics
			}
			tracker.reworkedDeliveryCohorts[cohort] = struct{}{}
		}
		tracker.metrics.Cohorts[cohort] = metrics
	}
	tracker.metrics.ReviewToEditCycles++
}

func cloneStringSet(values map[string]struct{}) map[string]struct{} {
	cloned := make(map[string]struct{}, len(values))
	for value := range values {
		cloned[value] = struct{}{}
	}
	return cloned
}

func stringSetValues(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	return result
}

func incrementTargetCounts(target *map[string]int, values []string) {
	if *target == nil {
		*target = map[string]int{}
	}
	for _, value := range values {
		(*target)[value]++
	}
}

func matchingTargets(targets []string, candidates map[string]struct{}) []string {
	var matched []string
	for _, target := range targets {
		if _, ok := candidates[target]; ok {
			matched = append(matched, target)
		}
	}
	return matched
}

func setContainsAll(values, required map[string]struct{}) bool {
	if len(required) == 0 {
		return false
	}
	for value := range required {
		if _, ok := values[value]; !ok {
			return false
		}
	}
	return true
}

func (tracker *deliveryReworkTracker) cohort(name string) deliveryCohortMetrics {
	if tracker.metrics.Cohorts == nil {
		tracker.metrics.Cohorts = map[string]deliveryCohortMetrics{}
	}
	return tracker.metrics.Cohorts[name]
}

func (tracker *deliveryReworkTracker) verification(name string) verificationMetrics {
	if tracker.metrics.VerificationChecks == nil {
		tracker.metrics.VerificationChecks = map[string]verificationMetrics{}
	}
	return tracker.metrics.VerificationChecks[name]
}

func cohortVerification(cohort *deliveryCohortMetrics, name string) verificationMetrics {
	if cohort.VerificationChecks == nil {
		cohort.VerificationChecks = map[string]verificationMetrics{}
	}
	return cohort.VerificationChecks[name]
}

func eventTargetCohorts(targets []string) map[string]struct{} {
	cohorts := map[string]struct{}{}
	for _, target := range targets {
		cohorts[deliveryTargetCohort(target)] = struct{}{}
	}
	if len(cohorts) == 0 {
		cohorts["(unknown)"] = struct{}{}
	}
	return cohorts
}

func deliveryTargetCohort(target string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(target)), "/")
	prefix := []string{}
	switch {
	case len(parts) >= 4 && parts[0] == ".workbench" && parts[1] == "repos":
		prefix = append(prefix, parts[2])
		parts = parts[3:]
	case len(parts) >= 3 && parts[0] == ".worktrees":
		parts = parts[2:]
	case len(parts) >= 5 && parts[0] == ".workbench" && parts[1] == "worktrees":
		prefix = append(prefix, parts[3])
		parts = parts[4:]
	}
	if len(parts) == 0 || parts[0] == "." {
		return strings.Join(append(prefix, "(root)"), "/")
	}
	if len(parts) == 1 {
		return strings.Join(append(prefix, "(root)"), "/")
	}
	depth := 1
	if len(parts) >= 3 {
		depth = 2
	}
	return strings.Join(append(prefix, parts[:depth]...), "/")
}

func deliveryTargetLabel(target string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(target)), "/")
	switch {
	case len(parts) >= 4 && parts[0] == ".workbench" && parts[1] == "repos":
		parts = parts[2:]
	case len(parts) >= 4 && parts[0] == ".worktrees":
		parts = parts[2:]
	case len(parts) >= 5 && parts[0] == ".workbench" && parts[1] == "worktrees":
		parts = parts[3:]
	}
	return strings.Join(parts, "/")
}

func testOperation(event normalizedSessionEvent, operations []string) bool {
	if event.Family == "tests" {
		return true
	}
	for _, operation := range operations {
		name := operation[strings.LastIndex(operation, "/")+1:]
		if name == "test" || strings.HasPrefix(name, "test-") {
			return true
		}
	}
	return false
}

func verificationCheckIDs(event normalizedSessionEvent, operations []string) []string {
	var checks []string
	for _, operation := range operations {
		name := operation[strings.LastIndex(operation, "/")+1:]
		if name == "test" || strings.HasPrefix(name, "test-") {
			checks = appendUniqueString(checks, operation)
		}
	}
	if len(checks) == 0 && event.Family == "tests" {
		checks = append(checks, "tests")
	}
	sort.Strings(checks)
	return checks
}

func downstreamCheckIDs(event normalizedSessionEvent, operations []string) []string {
	if event.Family == "review" || reviewOperation(event, operations) {
		return nil
	}
	var checks []string
	for _, operation := range operations {
		name := strings.ToLower(operation[strings.LastIndex(operation, "/")+1:])
		if downstreamCheckName(name) {
			checks = appendUniqueString(checks, operation)
		}
	}
	if len(checks) == 0 {
		switch event.Family {
		case "tests":
			checks = append(checks, "tests")
		case "build, lint, or install":
			checks = append(checks, "build/lint")
		}
	}
	sort.Strings(checks)
	return checks
}

func downstreamCheckName(name string) bool {
	for _, prefix := range []string{"test", "build", "lint", "check", "verify", "ci"} {
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			return true
		}
	}
	return false
}

func revertOperation(event normalizedSessionEvent) bool {
	if event.Family == "revert" || event.FirstFamily == "revert" || event.LastFamily == "revert" {
		return true
	}
	for _, family := range strings.Split(event.Shape, " -> ") {
		if family == "revert" {
			return true
		}
	}
	return false
}

func reworkTargetLever(target string) string {
	target = leverTargetPath(target)
	switch {
	case instructionTarget(target):
		return "instructions/docs"
	case toolingTarget(target):
		return "tooling"
	default:
		return "source code"
	}
}

func reworkTargetScope(target string) string {
	parts := strings.Split(filepath.ToSlash(target), "/")
	if len(parts) >= 3 && parts[0] == ".workbench" && parts[1] == "repos" {
		return parts[2]
	}
	return "(root)"
}

// completedDelivery reports a delivery that finished: a successful delivery
// operation, or a delivery the provider recorded directly.
func completedDelivery(event normalizedSessionEvent, operations []string) bool {
	if event.Kind == sessionEventDelivery {
		return true
	}
	return event.Kind == sessionEventToolOutput && !event.Failed && !event.OperationContinues &&
		deliveryOperation(event, operations)
}

func deliveryOperation(event normalizedSessionEvent, operations []string) bool {
	if event.Family == "delivery" {
		return true
	}
	for _, operation := range operations {
		if strings.HasSuffix(operation, "/pr") || strings.HasSuffix(operation, "/worktree-land") {
			return true
		}
	}
	return false
}

func reviewStart(event normalizedSessionEvent, operations []string) bool {
	if event.Kind != sessionEventToolCall || isContinuationPollTool(event.ToolName) {
		return false
	}
	if event.Family == "review" {
		return true
	}
	return reviewOperation(event, operations)
}

func reviewOperation(event normalizedSessionEvent, operations []string) bool {
	if event.Family == "review" {
		return true
	}
	for _, operation := range operations {
		if strings.HasSuffix(operation, "/comments-resolve") {
			return false
		}
	}
	for _, operation := range operations {
		if strings.HasSuffix(operation, "/review") || strings.HasSuffix(operation, "/comments") || strings.HasSuffix(operation, "/comments-wait") {
			return true
		}
	}
	return false
}

func addDeliveryReworkMetrics(target *deliveryReworkMetrics, addition deliveryReworkMetrics) {
	target.Deliveries += addition.Deliveries
	target.DeliveriesWithPreTests += addition.DeliveriesWithPreTests
	target.DeliveriesWithPreReview += addition.DeliveriesWithPreReview
	target.PostDeliveryReviewChecks += addition.PostDeliveryReviewChecks
	target.ReviewToEditCycles += addition.ReviewToEditCycles
	target.DeliveriesWithRework += addition.DeliveriesWithRework
	target.ReworkedDeliveriesWithPreTests += addition.ReworkedDeliveriesWithPreTests
	target.ReworkedDeliveriesWithPreReview += addition.ReworkedDeliveriesWithPreReview
	target.PostDeliveryEditCalls += addition.PostDeliveryEditCalls
	target.ReviewOutputBytes += addition.ReviewOutputBytes
	target.Sessions += addition.Sessions
	if target.ReworkLevers == nil {
		target.ReworkLevers = map[string]int{}
	}
	for lever, count := range addition.ReworkLevers {
		target.ReworkLevers[lever] += count
	}
	if target.ReworkScopes == nil {
		target.ReworkScopes = map[string]int{}
	}
	for scope, count := range addition.ReworkScopes {
		target.ReworkScopes[scope] += count
	}
	if target.ReworkTargets == nil {
		target.ReworkTargets = map[string]int{}
	}
	for name, count := range addition.ReworkTargets {
		target.ReworkTargets[name] += count
	}
	if target.Cohorts == nil {
		target.Cohorts = map[string]deliveryCohortMetrics{}
	}
	for cohort, metrics := range addition.Cohorts {
		current := target.Cohorts[cohort]
		addDeliveryCohortMetrics(&current, metrics)
		target.Cohorts[cohort] = current
	}
	addVerificationMetricsMap(&target.VerificationChecks, addition.VerificationChecks)
}

func addDeliveryCohortMetrics(target *deliveryCohortMetrics, addition deliveryCohortMetrics) {
	target.Deliveries += addition.Deliveries
	target.DeliveriesWithPreTests += addition.DeliveriesWithPreTests
	target.DeliveriesWithPreReview += addition.DeliveriesWithPreReview
	target.DeliveriesWithRework += addition.DeliveriesWithRework
	target.ReworkedDeliveriesWithPreTests += addition.ReworkedDeliveriesWithPreTests
	target.ReworkedDeliveriesWithPreReview += addition.ReworkedDeliveriesWithPreReview
	target.ReviewToEditCycles += addition.ReviewToEditCycles
	addVerificationMetricsMap(&target.VerificationChecks, addition.VerificationChecks)
}

func addVerificationMetricsMap(target *map[string]verificationMetrics, addition map[string]verificationMetrics) {
	if *target == nil {
		*target = map[string]verificationMetrics{}
	}
	for check, metrics := range addition {
		current := (*target)[check]
		current.Deliveries += metrics.Deliveries
		current.DeliveriesWithRework += metrics.DeliveriesWithRework
		current.Runs += metrics.Runs
		current.RepeatedRuns += metrics.RepeatedRuns
		current.FailedRuns += metrics.FailedRuns
		current.FailFixPassDeliveries += metrics.FailFixPassDeliveries
		(*target)[check] = current
	}
}

func addDownstreamQualityMetrics(target *downstreamQualityMetrics, addition downstreamQualityMetrics) {
	target.Deliveries += addition.Deliveries
	target.DeliveriesWithPreTests += addition.DeliveriesWithPreTests
	target.DeliveriesWithFailure += addition.DeliveriesWithFailure
	target.FailedDeliveriesWithPreTests += addition.FailedDeliveriesWithPreTests
	target.FailureRuns += addition.FailureRuns
	target.FollowUpEditCycles += addition.FollowUpEditCycles
	target.RedeliveryAttempts += addition.RedeliveryAttempts
	target.RecoveredDeliveries += addition.RecoveredDeliveries
	target.Reverts += addition.Reverts
	target.Sessions += addition.Sessions
	target.FailureSessions += addition.FailureSessions
	if target.FailureChecks == nil {
		target.FailureChecks = map[string]int{}
	}
	for check, count := range addition.FailureChecks {
		target.FailureChecks[check] += count
	}
	addIntCounts(&target.FailureTargets, addition.FailureTargets)
	addIntCounts(&target.FollowUpTargets, addition.FollowUpTargets)
	addIntCounts(&target.RevertTargets, addition.RevertTargets)
	if target.PreDeliveryChecks == nil {
		target.PreDeliveryChecks = map[string]downstreamCheckMetrics{}
	}
	for check, metrics := range addition.PreDeliveryChecks {
		current := target.PreDeliveryChecks[check]
		current.Deliveries += metrics.Deliveries
		current.DeliveriesWithFailure += metrics.DeliveriesWithFailure
		target.PreDeliveryChecks[check] = current
	}
	if target.Cohorts == nil {
		target.Cohorts = map[string]downstreamCohortMetrics{}
	}
	for cohort, metrics := range addition.Cohorts {
		current := target.Cohorts[cohort]
		current.Deliveries += metrics.Deliveries
		current.DeliveriesWithPreTests += metrics.DeliveriesWithPreTests
		current.DeliveriesWithFailure += metrics.DeliveriesWithFailure
		current.FailedDeliveriesWithPreTests += metrics.FailedDeliveriesWithPreTests
		current.FailureRuns += metrics.FailureRuns
		current.FollowUpEditCycles += metrics.FollowUpEditCycles
		current.RedeliveryAttempts += metrics.RedeliveryAttempts
		current.RecoveredDeliveries += metrics.RecoveredDeliveries
		current.Reverts += metrics.Reverts
		target.Cohorts[cohort] = current
	}
	target.timeToFailureSecondsObservations = append(
		target.timeToFailureSecondsObservations,
		addition.timeToFailureSecondsObservations...,
	)
	target.timeToRecoverySecondsObservations = append(
		target.timeToRecoverySecondsObservations,
		addition.timeToRecoverySecondsObservations...,
	)
	finalizeDownstreamQualityMetrics(target)
}

func addIntCounts(target *map[string]int, addition map[string]int) {
	if *target == nil {
		*target = map[string]int{}
	}
	for key, count := range addition {
		(*target)[key] += count
	}
}

func finalizeDownstreamQualityMetrics(metrics *downstreamQualityMetrics) {
	metrics.TimeToFailureSeconds = summarizeOutcomeDistribution(metrics.timeToFailureSecondsObservations)
	metrics.TimeToRecoverySeconds = summarizeOutcomeDistribution(metrics.timeToRecoverySecondsObservations)
}

func formatDownstreamPreDeliveryChecks(metrics downstreamQualityMetrics) string {
	type row struct {
		name    string
		metrics downstreamCheckMetrics
	}
	rows := make([]row, 0, len(metrics.PreDeliveryChecks))
	for name, check := range metrics.PreDeliveryChecks {
		if check.Deliveries == 0 {
			continue
		}
		rows = append(rows, row{name: name, metrics: check})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].metrics.Deliveries != rows[j].metrics.Deliveries {
			return rows[i].metrics.Deliveries > rows[j].metrics.Deliveries
		}
		return rows[i].name < rows[j].name
	})
	if len(rows) > 3 {
		rows = rows[:3]
	}
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		withoutDeliveries := metrics.Deliveries - row.metrics.Deliveries
		withoutFailures := metrics.DeliveriesWithFailure - row.metrics.DeliveriesWithFailure
		parts = append(parts, fmt.Sprintf(
			"%s %s/%s with failure vs %s/%s without",
			row.name,
			formatCodexCount(int64(row.metrics.DeliveriesWithFailure)),
			formatCodexCount(int64(row.metrics.Deliveries)),
			formatCodexCount(int64(withoutFailures)),
			formatCodexCount(int64(withoutDeliveries)),
		))
	}
	return strings.Join(parts, "; ")
}

func formatDownstreamCohorts(cohorts map[string]downstreamCohortMetrics, limit int) string {
	type row struct {
		name    string
		metrics downstreamCohortMetrics
	}
	rows := make([]row, 0, len(cohorts))
	for name, metrics := range cohorts {
		if metrics.DeliveriesWithFailure == 0 || name == "(unknown)" {
			continue
		}
		rows = append(rows, row{name: name, metrics: metrics})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].metrics.DeliveriesWithFailure != rows[j].metrics.DeliveriesWithFailure {
			return rows[i].metrics.DeliveriesWithFailure > rows[j].metrics.DeliveriesWithFailure
		}
		if rows[i].metrics.Deliveries != rows[j].metrics.Deliveries {
			return rows[i].metrics.Deliveries > rows[j].metrics.Deliveries
		}
		return rows[i].name < rows[j].name
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, fmt.Sprintf(
			"%s %s/%s failed, %s recovered, tests before %s/%s failures",
			row.name,
			formatCodexCount(int64(row.metrics.DeliveriesWithFailure)),
			formatCodexCount(int64(row.metrics.Deliveries)),
			formatCodexCount(int64(row.metrics.RecoveredDeliveries)),
			formatCodexCount(int64(row.metrics.FailedDeliveriesWithPreTests)),
			formatCodexCount(int64(row.metrics.DeliveriesWithFailure)),
		))
	}
	return strings.Join(parts, "; ")
}

func formatVerificationChecks(
	totalDeliveries,
	totalRework int,
	checks map[string]verificationMetrics,
	limit int,
) string {
	type row struct {
		name    string
		metrics verificationMetrics
	}
	rows := make([]row, 0, len(checks))
	for name, metrics := range checks {
		if metrics.Deliveries == 0 {
			continue
		}
		rows = append(rows, row{name: name, metrics: metrics})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].metrics.Deliveries != rows[j].metrics.Deliveries {
			return rows[i].metrics.Deliveries > rows[j].metrics.Deliveries
		}
		if rows[i].metrics.FailFixPassDeliveries != rows[j].metrics.FailFixPassDeliveries {
			return rows[i].metrics.FailFixPassDeliveries > rows[j].metrics.FailFixPassDeliveries
		}
		return rows[i].name < rows[j].name
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, row.name+" "+verificationCheckComparison(
			totalDeliveries,
			totalRework,
			row.metrics,
		))
	}
	return strings.Join(parts, "; ")
}

func formatDeliveryReworkTargets(targets map[string]int) string {
	labels := make(map[string]int, len(targets))
	for target, count := range targets {
		labels[deliveryTargetLabel(target)] += count
	}
	return formatMetricDimensions(labels)
}

func formatDeliveryReworkCohorts(cohorts map[string]deliveryCohortMetrics, limit int) string {
	type row struct {
		name    string
		metrics deliveryCohortMetrics
	}
	rows := make([]row, 0, len(cohorts))
	for name, metrics := range cohorts {
		if metrics.ReviewToEditCycles == 0 || name == "(unknown)" {
			continue
		}
		rows = append(rows, row{name: name, metrics: metrics})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].metrics.ReviewToEditCycles != rows[j].metrics.ReviewToEditCycles {
			return rows[i].metrics.ReviewToEditCycles > rows[j].metrics.ReviewToEditCycles
		}
		return rows[i].name < rows[j].name
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		testEvidence := fmt.Sprintf(
			"tests %s/%s",
			formatCodexCount(int64(row.metrics.DeliveriesWithPreTests)),
			formatCodexCount(int64(row.metrics.Deliveries)),
		)
		if comparison := deliveryTestComparison(row.metrics); comparison != "" {
			testEvidence = comparison
		}
		parts = append(parts, fmt.Sprintf(
			"%s %s/%s reworked, %s cycles, %s",
			row.name,
			formatCodexCount(int64(row.metrics.DeliveriesWithRework)),
			formatCodexCount(int64(row.metrics.Deliveries)),
			formatCodexCount(int64(row.metrics.ReviewToEditCycles)),
			testEvidence,
		))
	}
	return strings.Join(parts, "; ")
}
