package runner

import (
	"context"
	"testing"
	"time"

	"github.com/progamesigner/skirnir/internal/config"
	"github.com/progamesigner/skirnir/internal/huginn"
)

func TestTheRunnerSeesCancellationOnTheNextConfiguredRenewal(t *testing.T) {
	e := newEnv(t)
	e.huginn.cancelAfter = 1
	r := e.runner()
	c, err := config.Parse([]byte("huginn: " + e.server.URL + "/huginn/\nexecutors: {codex: {harness: codex}}\nrenew_every: 5\n"))
	if err != nil {
		t.Fatal(err)
	}
	r.config = c
	claim := decode[huginn.Claim](t, claimFor("renew", nil, none))
	h := &held{
		claim: claim, steering: newSteering(r.client, claim),
		log: r.log, ending: make(chan struct{}),
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		r.keep(ctx, h, cancel)
	}()
	defer func() { cancel(nil); <-done }()
	select {
	case <-h.ending:
		elapsed := time.Since(start)
		t.Logf("observed cancellation after %s", elapsed)
		same(t, h.why, "cancelled in Huginn")
		if elapsed < 5*time.Second {
			t.Fatal("renewed before the configured interval")
		}
	case <-time.After(8 * time.Second):
		t.Fatal("missed cancellation at the first five-second renewal")
	}
}
