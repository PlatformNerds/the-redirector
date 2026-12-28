package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// permanentError marks a failure that a retry would not change.
type permanentError struct{ error }

// push delivers the rules to all targets in parallel.
func (s *Syncer) push(ctx context.Context, data []byte) error {
	errs := make([]error, len(s.cfg.Targets))
	var wg sync.WaitGroup
	for i, target := range s.cfg.Targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			err := s.pushWithRetries(ctx, target, data)
			if s.metrics != nil {
				s.metrics.RecordPush(target.Name, err == nil, time.Since(start).Seconds())
			}
			s.mu.Lock()
			s.targetErrors[target.Name] = err
			s.mu.Unlock()
			if err != nil {
				errs[i] = fmt.Errorf("target %q: %w", target.Name, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (s *Syncer) pushWithRetries(ctx context.Context, target TargetConfig, data []byte) error {
	delay := s.cfg.Retry.Delay
	for attempt := 0; ; attempt++ {
		err := s.pushOnce(ctx, target, data)
		var permanent permanentError
		if err == nil || errors.As(err, &permanent) || attempt >= s.cfg.Retry.Attempts {
			return err
		}
		log.Warn().Err(err).Str("target", target.Name).Dur("retry_in", delay).Msg("Push failed")
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Minute)
	}
}

// pushOnce succeeds only if the target confirms that it uses the rules.
func (s *Syncer) pushOnce(ctx context.Context, target TargetConfig, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, target.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL+"/api/v1/config", bytes.NewReader(data))
	if err != nil {
		return permanentError{err}
	}
	req.Header.Set("Content-Type", "application/yaml")
	if target.APIKey != "" {
		req.Header.Set("X-API-Key", target.APIKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}

	var reply struct {
		Status  string `json:"status"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	parseErr := json.Unmarshal(body, &reply)
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("HTTP %d %s %s", resp.StatusCode, reply.Error, reply.Message)
		if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return permanentError{err}
		}
		return err
	}
	if parseErr != nil || (reply.Status != "applied" && reply.Status != "unchanged") {
		return permanentError{errors.New("the target did not confirm the rules; is it a redirector of version 1.0 or later?")}
	}
	if reply.Status == "applied" {
		log.Info().Str("target", target.Name).Msg("Rules applied")
	}
	return nil
}
