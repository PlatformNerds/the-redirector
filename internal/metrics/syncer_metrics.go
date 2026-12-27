// Package metrics provides Prometheus metrics for the redirector.
// This file defines metrics specific to the redirector-sync service.
package metrics

import (
	"context"
	"errors"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// SyncerMetrics holds Prometheus metrics for the redirector-sync service.
type SyncerMetrics struct {
	// Sync lifecycle
	SyncTotal         *prometheus.CounterVec
	SyncDuration      *prometheus.HistogramVec
	LastSyncTimestamp prometheus.Gauge
	LastSyncSuccess   prometheus.Gauge

	// Source fetch metrics
	FetchTotal    *prometheus.CounterVec
	FetchDuration *prometheus.HistogramVec

	// Whether the rules of a source could be used
	SourceUp          *prometheus.GaugeVec
	SourceLastSuccess *prometheus.GaugeVec

	// Target push metrics
	PushTotal    *prometheus.CounterVec
	PushDuration *prometheus.HistogramVec

	// Config metrics
	RulesFetched prometheus.Gauge
	LintErrors   *prometheus.CounterVec

	// Gatherer reads the metrics back, for /metrics
	Gatherer prometheus.Gatherer
}

// NewSyncerMetrics creates the metrics in a registry of their own.
func NewSyncerMetrics() *SyncerMetrics {
	registry := prometheus.NewRegistry()

	m := &SyncerMetrics{
		Gatherer: registry,

		SyncTotal: promauto.With(registry).NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "redirector_sync",
				Name:      "sync_total",
				Help:      "Total number of sync operations",
			},
			[]string{"status"}, // success, failure
		),

		SyncDuration: promauto.With(registry).NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: "redirector_sync",
				Name:      "sync_duration_seconds",
				Help:      "Duration of sync operations in seconds",
				Buckets:   []float64{.1, .25, .5, 1, 2.5, 5, 10, 30, 60},
			},
			[]string{"status"},
		),

		LastSyncTimestamp: promauto.With(registry).NewGauge(
			prometheus.GaugeOpts{
				Namespace: "redirector_sync",
				Name:      "last_sync_timestamp_seconds",
				Help:      "Unix timestamp of the last sync attempt",
			},
		),

		LastSyncSuccess: promauto.With(registry).NewGauge(
			prometheus.GaugeOpts{
				Namespace: "redirector_sync",
				Name:      "last_sync_success",
				Help:      "Whether the last sync was successful (1=success, 0=failure)",
			},
		),

		FetchTotal: promauto.With(registry).NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "redirector_sync",
				Name:      "fetch_total",
				Help:      "Total number of source fetch operations",
			},
			[]string{"source", "status"}, // success, failure, timeout
		),

		SourceUp: promauto.With(registry).NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: "redirector_sync",
				Name:      "source_up",
				Help:      "Whether the source delivered valid rules the last time (1=yes, 0=no)",
			},
			[]string{"source"},
		),

		SourceLastSuccess: promauto.With(registry).NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: "redirector_sync",
				Name:      "source_last_success_timestamp_seconds",
				Help:      "Unix timestamp of the last time the source delivered valid rules",
			},
			[]string{"source"},
		),

		FetchDuration: promauto.With(registry).NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: "redirector_sync",
				Name:      "fetch_duration_seconds",
				Help:      "Duration of source fetch operations in seconds",
				Buckets:   []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30},
			},
			[]string{"source"},
		),

		PushTotal: promauto.With(registry).NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "redirector_sync",
				Name:      "push_total",
				Help:      "Total number of config push operations to targets",
			},
			[]string{"target", "status"},
		),

		PushDuration: promauto.With(registry).NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: "redirector_sync",
				Name:      "push_duration_seconds",
				Help:      "Duration of config push operations in seconds",
				Buckets:   []float64{.05, .1, .25, .5, 1, 2.5, 5, 10},
			},
			[]string{"target"},
		),

		RulesFetched: promauto.With(registry).NewGauge(
			prometheus.GaugeOpts{
				Namespace: "redirector_sync",
				Name:      "rules_fetched",
				Help:      "Number of rules from the last successful fetch",
			},
		),

		LintErrors: promauto.With(registry).NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "redirector_sync",
				Name:      "lint_errors_total",
				Help:      "Total config lint errors encountered during sync",
			},
			[]string{"source"},
		),
	}

	// Register standard process collectors
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	return m
}

// RecordSync records a completed sync operation.
func (m *SyncerMetrics) RecordSync(success bool, durationSeconds float64) {
	status := "success"
	if !success {
		status = "failure"
	}
	m.SyncTotal.WithLabelValues(status).Inc()
	m.SyncDuration.WithLabelValues(status).Observe(durationSeconds)
	m.LastSyncTimestamp.SetToCurrentTime()
	if success {
		m.LastSyncSuccess.Set(1)
	} else {
		m.LastSyncSuccess.Set(0)
	}
}

// RecordFetch records a source fetch operation.
func (m *SyncerMetrics) RecordFetch(source string, err error, durationSeconds float64) {
	status := "success"
	if errors.Is(err, context.DeadlineExceeded) {
		status = "timeout"
	} else if err != nil {
		status = "failure"
	}
	m.FetchTotal.WithLabelValues(source, status).Inc()
	m.FetchDuration.WithLabelValues(source).Observe(durationSeconds)
}

// RecordSource records whether a source delivered valid rules.
func (m *SyncerMetrics) RecordSource(source string, up bool) {
	if !up {
		m.SourceUp.WithLabelValues(source).Set(0)
		return
	}
	m.SourceUp.WithLabelValues(source).Set(1)
	m.SourceLastSuccess.WithLabelValues(source).SetToCurrentTime()
}

// RecordPush records a config push to a target.
func (m *SyncerMetrics) RecordPush(target string, success bool, durationSeconds float64) {
	status := "success"
	if !success {
		status = "failure"
	}
	m.PushTotal.WithLabelValues(target, status).Inc()
	m.PushDuration.WithLabelValues(target).Observe(durationSeconds)
}

// RecordLintError records a lint error for a source.
func (m *SyncerMetrics) RecordLintError(source string) {
	m.LintErrors.WithLabelValues(source).Inc()
}
