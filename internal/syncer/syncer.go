package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/PlatformNerds/the-redirector/internal/config"
	"github.com/PlatformNerds/the-redirector/internal/metrics"
	"github.com/PlatformNerds/the-redirector/internal/providers"
)

// changeDelay collects changes that arrive together into one sync.
const changeDelay = 500 * time.Millisecond

// Syncer fetches, merges and delivers redirect rules.
type Syncer struct {
	cfg           *Config
	sources       []providers.Source
	sourceConfigs []SourceConfig // same order as sources
	client        *http.Client
	metrics       *metrics.SyncerMetrics // may be nil
	busy          chan struct{}          // held while a sync runs
	fetching      []chan struct{}        // one per source, held while it is fetched

	// Only used by the running sync
	lastGood map[int]*config.Config

	mu           sync.RWMutex
	lastReport   *MergeReport
	sourceState  []sourceState // same order as sources
	syncStarted  time.Time     // zero while no sync runs
	lastSyncErr  error
	targetErrors map[string]error // nil for a target that accepted the rules
	syncCount    int64
	syncErrors   int64
	lastSyncTime time.Time
}

// New creates a Syncer. m may be nil.
func New(cfg *Config, m *metrics.SyncerMetrics) (*Syncer, error) {
	if err := cfg.prepare(); err != nil {
		return nil, err
	}
	s := newSyncer(cfg, m)
	for _, src := range cfg.Sources {
		factory, ok := providers.Registry.Get(src.Type)
		if !ok {
			_ = s.Close()
			return nil, fmt.Errorf("source %q: unknown type %q", src.Name, src.Type)
		}
		source, err := factory(src.Config)
		if err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("source %q: %w", src.Name, err)
		}
		s.sources = append(s.sources, source)
	}
	return s, nil
}

func newSyncer(cfg *Config, m *metrics.SyncerMetrics) *Syncer {
	fetching := make([]chan struct{}, len(cfg.Sources))
	for i := range fetching {
		fetching[i] = make(chan struct{}, 1)
	}
	return &Syncer{
		fetching:      fetching,
		sourceState:   make([]sourceState, len(cfg.Sources)),
		cfg:           cfg,
		sourceConfigs: cfg.Sources,
		metrics:       m,
		busy:          make(chan struct{}, 1),
		lastGood:      map[int]*config.Config{},
		targetErrors:  map[string]error{},
		client: &http.Client{
			// A redirect would take the API key somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Run serves webhooks and monitoring, and syncs periodically and whenever a
// source changes, until ctx ends.
func (s *Syncer) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	servers, err := s.listen()
	if err != nil {
		return err
	}
	defer servers.shutdown()

	s.logSync(ctx, "initial")
	changes := s.watchSources(ctx)
	ticker := time.NewTicker(s.cfg.SyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-servers.failed:
			return err
		case <-ticker.C:
			s.logSync(ctx, "interval")
		case <-changes:
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(changeDelay):
			}
			select {
			case <-changes:
			default:
			}
			s.logSync(ctx, "source change")
		}
	}
}

func (s *Syncer) logSync(ctx context.Context, trigger string) {
	if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
		log.Error().Err(err).Str("trigger", trigger).Msg("Sync failed")
	}
}

// watchSources signals when any source reports a change. What a source
// reports is only its own part, so the change always causes a full sync.
func (s *Syncer) watchSources(ctx context.Context) <-chan struct{} {
	changes := make(chan struct{}, 1)
	for i, source := range s.sources {
		if !source.SupportsWatch() {
			continue
		}
		name := s.sourceConfigs[i].Name
		updates, err := source.Watch(ctx)
		if err != nil {
			log.Error().Err(err).Str("source", name).Msg("Cannot watch source, relying on sync_interval")
			continue
		}
		go func() {
			for range updates {
				log.Info().Str("source", name).Msg("Source changed")
				select {
				case changes <- struct{}{}:
				default: // a sync is already due
				}
			}
		}()
	}
	return changes
}

// Sync fetches all sources and delivers the result. Syncs do not overlap.
func (s *Syncer) Sync(ctx context.Context) error {
	select {
	case s.busy <- struct{}{}:
		defer func() { <-s.busy }()
	case <-ctx.Done():
		return ctx.Err()
	}

	start := time.Now()
	s.mu.Lock()
	s.syncStarted = start
	s.mu.Unlock()
	err := s.sync(ctx)
	s.mu.Lock()
	s.syncStarted, s.lastSyncErr = time.Time{}, err
	s.syncCount++
	s.lastSyncTime = time.Now()
	if err != nil {
		s.syncErrors++
	}
	s.mu.Unlock()
	if s.metrics != nil {
		s.metrics.RecordSync(err == nil, time.Since(start).Seconds())
	}
	return err
}

func (s *Syncer) sync(ctx context.Context) error {
	cfg, err := s.fetchAndMerge(ctx)
	if err != nil {
		return err
	}
	if s.metrics != nil {
		s.metrics.RulesFetched.Set(float64(len(cfg.Rules)))
	}
	data, err := config.MarshalRules(cfg)
	if err != nil {
		return err
	}
	// Targets are updated even if nothing changed: one that restarted has only
	// its local rules again.
	return errors.Join(s.writeOutput(data), s.push(ctx, data))
}

// Preview fetches and merges without delivering anything, and returns the
// document that would be delivered.
func (s *Syncer) Preview(ctx context.Context) ([]byte, *MergeReport, error) {
	s.busy <- struct{}{}
	defer func() { <-s.busy }()
	cfg, err := s.fetchAndMerge(ctx)
	if err != nil {
		return nil, s.lastMergeReport(), err
	}
	data, err := config.MarshalRules(cfg)
	return data, s.lastMergeReport(), err
}

// writeOutput replaces the output file, if one is configured and its content
// changed. A reader sees either the old or the new version.
func (s *Syncer) writeOutput(data []byte) (err error) {
	out := s.cfg.Output.File
	if out == nil {
		return nil
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("writing output file: %w", err)
		}
	}()
	if old, err := os.ReadFile(out.Path); err == nil && string(old) == string(data) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(out.Path), ".redirector-sync-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails after the rename
	defer tmp.Close()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := errors.Join(tmp.Chmod(out.Mode.Perm()), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), out.Path)
}

// Status is the state of the syncer, as served by /status.
type Status struct {
	SyncCount       int64          `json:"sync_count"`
	SyncErrors      int64          `json:"sync_errors"`
	LastSyncTime    time.Time      `json:"last_sync_time"`
	Targets         []TargetStatus `json:"targets"`
	Sources         []SourceStatus `json:"sources"`
	LastMergeReport *MergeReport   `json:"last_merge_report,omitempty"`
}

// SourceStatus describes a source. Error is why it could not be used the last
// time, in which case the rules of LastSuccess are still in use.
type SourceStatus struct {
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Prefix      string    `json:"prefix"`
	Priority    int       `json:"priority"`
	Healthy     bool      `json:"healthy"`
	Error       string    `json:"error,omitempty"`
	LastSuccess time.Time `json:"last_success,omitzero"`
}

// sourceState is the outcome of the latest attempts to use a source.
type sourceState struct {
	err         error
	lastSuccess time.Time
}

// TargetStatus describes a target. It is healthy if it accepted the rules of
// the latest push.
type TargetStatus struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
}

// GetStatus returns the current state.
func (s *Syncer) GetStatus() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	status := Status{
		SyncCount:       s.syncCount,
		SyncErrors:      s.syncErrors,
		LastSyncTime:    s.lastSyncTime,
		Targets:         []TargetStatus{},
		Sources:         []SourceStatus{},
		LastMergeReport: s.lastReport,
	}
	for _, t := range s.cfg.Targets {
		err, pushed := s.targetErrors[t.Name]
		target := TargetStatus{Name: t.Name, URL: t.URL, Healthy: pushed && err == nil}
		if err != nil {
			target.Error = err.Error()
		}
		status.Targets = append(status.Targets, target)
	}
	for i, src := range s.sourceConfigs {
		state := s.sourceState[i]
		source := SourceStatus{
			Name: src.Name, Type: src.Type, Prefix: src.Prefix, Priority: src.Priority,
			Healthy: state.err == nil && !state.lastSuccess.IsZero(), LastSuccess: state.lastSuccess,
		}
		if state.err != nil {
			source.Error = state.err.Error()
		}
		status.Sources = append(status.Sources, source)
	}
	return status
}

// recordSource notes whether a source delivered usable rules.
func (s *Syncer) recordSource(i int, err error) {
	s.mu.Lock()
	s.sourceState[i].err = err
	if err == nil {
		s.sourceState[i].lastSuccess = time.Now()
	}
	s.mu.Unlock()
	if s.metrics != nil {
		s.metrics.RecordSource(s.sourceConfigs[i].Name, err == nil)
	}
}

// Health is "healthy"; "degraded" if the last sync failed or a source could
// not be used; or "stalled" if a sync takes longer than all of its timeouts.
func (s *Syncer) Health() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.syncStarted.IsZero() && time.Since(s.syncStarted) > s.maxSyncDuration() {
		return "stalled"
	}
	if s.lastSyncErr != nil {
		return "degraded"
	}
	for _, state := range s.sourceState {
		if state.err != nil {
			return "degraded"
		}
	}
	return "healthy"
}

func (s *Syncer) maxSyncDuration() time.Duration {
	var fetch, push time.Duration
	for _, src := range s.sourceConfigs {
		fetch += src.Timeout // one after the other in failover mode
	}
	for _, t := range s.cfg.Targets {
		push = max(push, time.Duration(s.cfg.Retry.Attempts+1)*(t.Timeout+time.Minute)) // the longest retry delay
	}
	return fetch + push + time.Minute
}

func (s *Syncer) lastMergeReport() *MergeReport {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastReport
}

// Close releases the sources.
func (s *Syncer) Close() error {
	var errs []error
	for _, source := range s.sources {
		errs = append(errs, source.Close())
	}
	return errors.Join(errs...)
}
