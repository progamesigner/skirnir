package runner

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/progamesigner/skirnir/internal/huginn"
)

const (
	// Huginn takes this many events in one request.
	batch = 100
	// Events kept while Huginn does not answer; the oldest go first.
	kept = 2000
)

// stream sends an attempt's events to Huginn in order, and again until it takes them.
type stream struct {
	client *huginn.Client
	claim  *huginn.Claim
	every  time.Duration
	log    *slog.Logger

	mu      sync.Mutex
	seq     int
	pending []huginn.Event
	// One flush at a time, so batches go out in order.
	flushing sync.Mutex
}

func (s *stream) add(name string, data map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	s.pending = append(s.pending, huginn.Event{Seq: s.seq, Event: name, Data: data})
	if over := len(s.pending) - kept; over > 0 {
		s.pending = append(s.pending[:0], s.pending[over:]...)
	}
}

// run sends what is pending every interval until ctx ends, then what is left.
func (s *stream) run(ctx context.Context) {
	ticker := time.NewTicker(s.every)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.flush(context.WithoutCancel(ctx))
		case <-ctx.Done():
			for range tries {
				if s.flush(context.WithoutCancel(ctx)) {
					return
				}
				time.Sleep(s.every)
			}
			return
		}
	}
}

// flush sends the pending events and answers whether Huginn took them all.
func (s *stream) flush(ctx context.Context) bool {
	s.flushing.Lock()
	defer s.flushing.Unlock()
	for {
		s.mu.Lock()
		// NOTE: a copy, since add may shift the pending events while they are sent
		events := slices.Clone(s.pending[:min(len(s.pending), batch)])
		s.mu.Unlock()
		if len(events) == 0 {
			return true
		}
		last := events[len(events)-1].Seq
		accepted, err := s.client.Publish(ctx, s.claim, events)
		var refused *huginn.RefusedError
		switch {
		case errors.Is(err, huginn.ErrLost):
			// NOTE: the keeper stops the attempt; its events have nowhere to go
			s.drop(int(^uint(0) >> 1))
			return true
		case errors.As(err, &refused):
			// NOTE: sent again, the batch would be refused again and hold up the rest
			s.log.Warn("Huginn refused events", "error", err)
			s.drop(last)
			continue
		case err != nil:
			s.log.Warn("sending events failed", "error", err)
			return false
		}
		s.drop(accepted)
		// NOTE: Huginn keeps what it could not show unaccepted; try again later
		if accepted < last {
			return false
		}
	}
}

// drop forgets the events up to seq.
func (s *stream) drop(seq int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := 0
	for i < len(s.pending) && s.pending[i].Seq <= seq {
		i++
	}
	s.pending = append(s.pending[:0], s.pending[i:]...)
}
