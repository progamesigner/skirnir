package runner

import (
	"context"
	"sync"

	"github.com/progamesigner/skirnir/internal/huginn"
)

// steering carries the instructions sent to a run under way, from the lease to the harness.
// Huginn repeats a steer on every renewal until the runner lists it as consumed, so each
// is taken once, by its id, and acknowledged only once a turn finished with it.
type steering struct {
	client *huginn.Client
	claim  *huginn.Claim

	// NOTE: the keeper and the turns both renew; one at a time keeps the lists right
	mu sync.Mutex
	// Received and not yet handed to the harness, oldest first.
	waiting []huginn.Steer
	// Handed to the turn under way; a failed turn leaves them to the next attempt.
	taken []string
	// A turn finished with them; Huginn has not heard so.
	used []string
	seen map[string]bool
}

func newSteering(client *huginn.Client, claim *huginn.Claim) *steering {
	return &steering{client: client, claim: claim, seen: map[string]bool{}}
}

// renew renews the lease, acknowledging the steers used so far.
func (s *steering) renew(ctx context.Context) (*huginn.Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.used[:min(len(s.used), huginn.MostConsumed)]
	lease, err := s.client.Renew(ctx, s.claim, sent)
	if err != nil {
		return nil, err
	}
	s.used = s.used[len(sent):]
	for _, steer := range lease.Steers {
		if !s.seen[steer.ID] {
			s.seen[steer.ID] = true
			s.waiting = append(s.waiting, steer)
		}
	}
	return lease, nil
}

// take answers the waiting steers' texts, now handed to the next turn.
func (s *steering) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	texts := make([]string, len(s.waiting))
	for i, steer := range s.waiting {
		texts[i] = steer.Text
		s.taken = append(s.taken, steer.ID)
	}
	s.waiting = nil
	return texts
}

// finish says the turn that took the steers finished; they are acknowledged next.
func (s *steering) finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used = append(s.used, s.taken...)
	s.taken = nil
}

func (s *steering) unacknowledged() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.used) > 0
}
