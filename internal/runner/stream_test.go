package runner

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/progamesigner/skirnir/internal/huginn"
)

func TestEventsHuginnDidNotTakeAreSentAgainInOrder(t *testing.T) {
	answers := []int{500, 2, 3}
	var seen [][]int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent struct{ Events []huginn.Event }
		_ = json.NewDecoder(r.Body).Decode(&sent)
		var seqs []int
		for _, e := range sent.Events {
			seqs = append(seqs, e.Seq)
		}
		seen = append(seen, seqs)
		answer := answers[0]
		answers = answers[1:]
		if answer == 500 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"accepted": answer})
	}))
	defer server.Close()
	s := &stream{client: huginn.New(server.URL, "k"), claim: decode[huginn.Claim](t, claimFor("s2", object{}, none)), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, text := range []string{"a", "b", "c"} {
		s.add("progress", object{"text": text})
	}
	ctx := context.Background()
	// NOTE: Huginn showed only the first two; the third goes again
	same(t, []bool{s.flush(ctx), s.flush(ctx), s.flush(ctx)}, []bool{false, false, true})
	same(t, seen, [][]int{{1, 2, 3}, {1, 2, 3}, {3}})
	same(t, len(s.pending), 0)
}

func TestAStreamKeepsOnlyTheLatestEvents(t *testing.T) {
	s := &stream{}
	for i := range kept + 1 {
		s.add("progress", object{"i": i})
	}
	same(t, [2]int{len(s.pending), s.pending[0].Seq}, [2]int{kept, 2})
}
