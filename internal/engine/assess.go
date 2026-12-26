// Copyright 2017-2018 The Argo Authors (ported portions from argoproj/argo-rollouts v1.11.0)
// Copyright 2026 Faizan Parvez (offline virtual-time adaptations)
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at http://www.apache.org/licenses/LICENSE-2.0
//
// This file adapts unexported reconciliation helpers from
// github.com/argoproj/argo-rollouts v1.11.0 (analysis/analysis.go)
// for deterministic offline virtual-time evaluation.

package engine

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	analysisutil "github.com/argoproj/argo-rollouts/utils/analysis"
	"github.com/argoproj/argo-rollouts/utils/defaults"
)

const (
	// DefaultMeasurementHistoryLimit mirrors argoproj/argo-rollouts v1.11.0
	// analysis/analysis.go:27.
	DefaultMeasurementHistoryLimit = 10
	// DefaultErrorRetryInterval mirrors argoproj/argo-rollouts v1.11.0
	// analysis/analysis.go:30.
	DefaultErrorRetryInterval = 10 * time.Second
)

// generateMetricTasks mirrors argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:201-273 for synchronous Prometheus metrics (no in-flight Resume/Terminate).
// Because virtual time jumps straight to the next scheduled timestamp, deadline checks use
// !now.Before(deadline) rather than strict now.After(deadline).
func generateMetricTasks(run *v1alpha1.AnalysisRun, metrics []v1alpha1.Metric, now time.Time) []v1alpha1.Metric {
	var tasks []v1alpha1.Metric
	terminating := analysisutil.IsTerminating(run)

	for _, metric := range metrics {
		if analysisutil.MetricCompleted(run, metric.Name) {
			continue
		}
		if terminating {
			continue
		}
		lastMeasurement := analysisutil.LastMeasurement(run, metric.Name)
		if lastMeasurement == nil {
			if metric.InitialDelay != "" {
				if run.Status.StartedAt == nil {
					continue
				}
				duration, err := metric.InitialDelay.Duration()
				if err != nil {
					continue
				}
				if run.Status.StartedAt.Add(duration).After(now) {
					continue
				}
			}
			tasks = append(tasks, metric)
			continue
		}
		metricResult := analysisutil.GetResult(run, metric.Name)
		effectiveCount := metric.EffectiveCount()
		if effectiveCount != nil && metricResult.Count >= int32(effectiveCount.IntValue()) {
			continue
		}
		interval := DefaultErrorRetryInterval
		if lastMeasurement.Phase != v1alpha1.AnalysisPhaseError && metric.Interval != "" {
			parsedInterval, err := metric.Interval.Duration()
			if err != nil {
				continue
			}
			interval = parsedInterval
		}
		if !now.Before(lastMeasurement.FinishedAt.Add(interval)) {
			tasks = append(tasks, metric)
		}
	}
	return tasks
}

// recordMeasurement updates MetricResult counters identically to argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:416-439. Note that Error does not increment Count and does reset ConsecutiveSuccess.
func recordMeasurement(result *v1alpha1.MetricResult, m v1alpha1.Measurement) {
	if m.Phase.Completed() {
		switch m.Phase {
		case v1alpha1.AnalysisPhaseSuccessful:
			result.Successful++
			result.Count++
			result.ConsecutiveError = 0
			result.ConsecutiveSuccess++
		case v1alpha1.AnalysisPhaseFailed:
			result.Failed++
			result.Count++
			result.ConsecutiveError = 0
			result.ConsecutiveSuccess = 0
		case v1alpha1.AnalysisPhaseInconclusive:
			result.Inconclusive++
			result.Count++
			result.ConsecutiveError = 0
			result.ConsecutiveSuccess = 0
		case v1alpha1.AnalysisPhaseError:
			result.Error++
			result.ConsecutiveError++
			result.ConsecutiveSuccess = 0
		}
	}
	result.Measurements = append(result.Measurements, m)
}

// assessRunStatus mirrors argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:480-617 (dry-run metrics are rejected in v0.1).
func assessRunStatus(run *v1alpha1.AnalysisRun, metrics []v1alpha1.Metric, now time.Time) (v1alpha1.AnalysisPhase, string) {
	var worstStatus v1alpha1.AnalysisPhase
	var worstMessage string
	terminating := analysisutil.IsTerminating(run)
	everythingCompleted := true

	if run.Status.StartedAt == nil {
		metaNow := metav1.NewTime(now)
		run.Status.StartedAt = &metaNow
	}
	if run.Spec.Terminate {
		worstMessage = "Run Terminated"
	}

	runSummary := v1alpha1.RunSummary{}
	for _, metric := range metrics {
		runSummary.Count++
		if result := analysisutil.GetResult(run, metric.Name); result != nil {
			metricStatus := assessMetricStatus(metric, *result, terminating)
			if result.Phase != metricStatus {
				if lastMeasurement := analysisutil.LastMeasurement(run, metric.Name); lastMeasurement != nil {
					result.Message = lastMeasurement.Message
				}
				result.Phase = metricStatus
				analysisutil.SetResult(run, *result)
			}
			if !metricStatus.Completed() {
				everythingCompleted = false
			} else {
				phase, message := assessMetricFailureInconclusiveOrError(metric, *result)
				if worstStatus == "" || analysisutil.IsWorse(worstStatus, metricStatus) {
					worstStatus = metricStatus
					if message != "" {
						worstMessage = fmt.Sprintf("Metric \"%s\" assessed %s due to %s", metric.Name, metricStatus, message)
						if result.Message != "" {
							worstMessage += fmt.Sprintf(": \"Error Message: %s\"", result.Message)
						}
					}
				}
				switch phase {
				case v1alpha1.AnalysisPhaseError:
					runSummary.Error++
				case v1alpha1.AnalysisPhaseFailed:
					runSummary.Failed++
				case v1alpha1.AnalysisPhaseInconclusive:
					runSummary.Inconclusive++
				case v1alpha1.AnalysisPhaseSuccessful:
					runSummary.Successful++
				default:
					runSummary.Successful++
				}
			}
		} else {
			everythingCompleted = false
		}
	}

	worstMessage = strings.TrimSpace(worstMessage)
	run.Status.RunSummary = runSummary
	if terminating {
		if worstStatus == "" {
			return v1alpha1.AnalysisPhaseSuccessful, worstMessage
		}
		return worstStatus, worstMessage
	}
	if !everythingCompleted || worstStatus == "" {
		return v1alpha1.AnalysisPhaseRunning, ""
	}
	return worstStatus, worstMessage
}

// assessMetricStatus mirrors argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:623-700.
func assessMetricStatus(metric v1alpha1.Metric, result v1alpha1.MetricResult, terminating bool) v1alpha1.AnalysisPhase {
	if result.Phase.Completed() {
		return result.Phase
	}
	if len(result.Measurements) == 0 {
		if terminating {
			return v1alpha1.AnalysisPhaseSuccessful
		}
		return v1alpha1.AnalysisPhasePending
	}
	lastMeasurement := result.Measurements[len(result.Measurements)-1]
	if !lastMeasurement.Phase.Completed() {
		return v1alpha1.AnalysisPhaseRunning
	}

	phaseFailureInconclusiveOrError, _ := assessMetricFailureInconclusiveOrError(metric, result)
	if phaseFailureInconclusiveOrError != "" {
		return phaseFailureInconclusiveOrError
	}

	if metric.ConsecutiveSuccessLimit != nil && metric.ConsecutiveSuccessLimit.IntValue() > 0 && result.ConsecutiveSuccess >= int32(metric.ConsecutiveSuccessLimit.IntValue()) {
		return v1alpha1.AnalysisPhaseSuccessful
	}

	effectiveCount := metric.EffectiveCount()
	if effectiveCount != nil && result.Count >= int32(effectiveCount.IntValue()) {
		failureApplicable := (metric.FailureLimit != nil && metric.FailureLimit.IntValue() >= 0) || metric.FailureLimit == nil
		successApplicable := metric.ConsecutiveSuccessLimit != nil && metric.ConsecutiveSuccessLimit.IntValue() > 0

		if failureApplicable && successApplicable {
			return v1alpha1.AnalysisPhaseInconclusive
		} else if successApplicable {
			return v1alpha1.AnalysisPhaseFailed
		}
		return v1alpha1.AnalysisPhaseSuccessful
	}

	if terminating {
		return v1alpha1.AnalysisPhaseSuccessful
	}
	return v1alpha1.AnalysisPhaseRunning
}

// assessMetricFailureInconclusiveOrError mirrors argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:702-733. Order matches upstream: failure, inconclusive, then error.
func assessMetricFailureInconclusiveOrError(metric v1alpha1.Metric, result v1alpha1.MetricResult) (v1alpha1.AnalysisPhase, string) {
	var message string
	var phase v1alpha1.AnalysisPhase

	failureLimit := int32(0)
	if metric.FailureLimit != nil {
		failureLimit = int32(metric.FailureLimit.IntValue())
	}
	if failureLimit >= 0 && result.Failed > failureLimit {
		phase = v1alpha1.AnalysisPhaseFailed
		message = fmt.Sprintf("failed (%d) > failureLimit (%d)", result.Failed, failureLimit)
	}

	inconclusiveLimit := int32(0)
	if metric.InconclusiveLimit != nil {
		inconclusiveLimit = int32(metric.InconclusiveLimit.IntValue())
	}
	if result.Inconclusive > inconclusiveLimit {
		phase = v1alpha1.AnalysisPhaseInconclusive
		message = fmt.Sprintf("inconclusive (%d) > inconclusiveLimit (%d)", result.Inconclusive, inconclusiveLimit)
	}

	consecutiveErrorLimit := defaults.GetConsecutiveErrorLimitOrDefault(&metric)
	if result.ConsecutiveError > consecutiveErrorLimit {
		phase = v1alpha1.AnalysisPhaseError
		message = fmt.Sprintf("consecutiveErrors (%d) > consecutiveErrorLimit (%d)", result.ConsecutiveError, consecutiveErrorLimit)
	}
	return phase, message
}

// calculateNextReconcileTime mirrors argoproj/argo-rollouts v1.11.0
// analysis/analysis.go:735-797.
func calculateNextReconcileTime(run *v1alpha1.AnalysisRun, metrics []v1alpha1.Metric, now time.Time) *time.Time {
	var reconcileTime *time.Time
	for _, metric := range metrics {
		if analysisutil.MetricCompleted(run, metric.Name) {
			continue
		}
		lastMeasurement := analysisutil.LastMeasurement(run, metric.Name)
		if lastMeasurement == nil {
			if metric.InitialDelay != "" {
				startTime := now
				if run.Status.StartedAt != nil {
					startTime = run.Status.StartedAt.Time
				}
				parsedInterval, err := metric.InitialDelay.Duration()
				if err != nil {
					continue
				}
				endInitialDelay := startTime.Add(parsedInterval)
				if reconcileTime == nil || reconcileTime.After(endInitialDelay) {
					reconcileTime = &endInitialDelay
				}
			}
			continue
		}
		if lastMeasurement.FinishedAt == nil {
			if lastMeasurement.ResumeAt != nil {
				t := lastMeasurement.ResumeAt.Time
				if reconcileTime == nil || reconcileTime.After(t) {
					reconcileTime = &t
				}
			}
			continue
		}
		metricResult := analysisutil.GetResult(run, metric.Name)
		effectiveCount := metric.EffectiveCount()
		if effectiveCount != nil && metricResult.Count >= int32(effectiveCount.IntValue()) {
			continue
		}
		var interval time.Duration
		if lastMeasurement.Phase == v1alpha1.AnalysisPhaseError {
			interval = DefaultErrorRetryInterval
		} else if metric.Interval != "" {
			parsedInterval, err := metric.Interval.Duration()
			if err != nil {
				continue
			}
			interval = parsedInterval
		} else {
			continue
		}
		metricReconcileTime := lastMeasurement.FinishedAt.Add(interval)
		if reconcileTime == nil || reconcileTime.After(metricReconcileTime) {
			reconcileTime = &metricReconcileTime
		}
	}
	return reconcileTime
}

// garbageCollectMeasurements trims MetricResult.Measurements to the configured retention limit
// (or DefaultMeasurementHistoryLimit when unset or non-positive), mirroring
// argoproj/argo-rollouts v1.11.0 analysis/analysis.go:806-845. Cumulative counters stay intact.
func garbageCollectMeasurements(run *v1alpha1.AnalysisRun, retentionMap map[string]*v1alpha1.MeasurementRetention, defaultLimit int) {
	for i, result := range run.Status.MetricResults {
		length := len(result.Measurements)
		limit := defaultLimit
		if rule := retentionMap[result.Name]; rule != nil && rule.Limit > 0 {
			limit = int(rule.Limit)
		}
		if limit >= 0 && length > limit {
			result.Measurements = result.Measurements[length-limit : length]
		}
		run.Status.MetricResults[i] = result
	}
}
