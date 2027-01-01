package huginn

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// quietConn is a connection whose other end hears nothing once it is silent.
type quietConn struct {
	net.Conn
	silent *atomic.Bool
}

func (c quietConn) Write(data []byte) (int, error) {
	if c.silent.Load() {
		return len(data), nil
	}
	return c.Conn.Write(data)
}

// pipes is a listener for the connections dialled in memory.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if conn, ok := <-p; ok {
		return conn, nil
	}
	return nil, net.ErrClosed
}
func (p pipes) Close() error   { return nil }
func (p pipes) Addr() net.Addr { return &net.TCPAddr{} }

func TestALeaseIsRenewedInTimeAfterItsConnectionGoesSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var protocols http.Protocols
		protocols.SetUnencryptedHTTP2(true)
		dialled := make(pipes)
		server := &http.Server{Protocols: &protocols, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"lease_until": "2027-01-01T00:00:00Z"}`)
		})}
		go server.Serve(dialled)
		client := New("http://huginn.test", "k")
		transport := client.HTTP.Transport.(*http.Transport)
		transport.Protocols, transport.Proxy = &protocols, nil
		silent := new(atomic.Bool)
		transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
			ours, theirs := net.Pipe()
			dialled <- theirs
			return quietConn{ours, silent}, nil
		}
		defer func() { transport.CloseIdleConnections(); close(dialled); server.Close() }()
		renew := func() error {
			_, err := client.Renew(t.Context(), &Claim{}, nil)
			return err
		}
		if err := renew(); err != nil {
			t.Fatal(err)
		}
		silent.Store(true)
		silent = new(atomic.Bool)
		// NOTE: renewals start every 30 seconds, and the lease lasts 90
		time.Sleep(30 * time.Second)
		_ = renew()
		if err := renew(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestARefusedClaimSaysWhy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"error": "VALIDATION_ERROR", "detail": "no executor for runner-key", "sent": "Bearer runner-key"}`)
	}))
	defer server.Close()
	_, err := New(server.URL, "runner-key").Claim(t.Context(), []string{"codex"}, 1)
	if err == nil || !strings.HasSuffix(err.Error(), ": VALIDATION_ERROR no executor for [token]") {
		t.Fatal(err)
	}
}

func TestAnAnswerWithoutALeaseIsNoRenewal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{}") }))
	defer server.Close()
	if lease, err := New(server.URL, "k").Renew(t.Context(), &Claim{}, nil); err == nil {
		t.Fatal(lease)
	}
}

func TestNoTokenLeavesInARequestsBodyHoweverItIsWritten(t *testing.T) {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = r.Header.Get("Authorization") + " " + string(body)
		io.WriteString(w, "{}")
	}))
	defer server.Close()
	events := []Event{{1, "tool", map[string]any{"name": `run a&b"c with attempt-1`}}}
	if _, err := New(server.URL, `a&b"c`).Publish(t.Context(), &Claim{Token: "attempt-1"}, events); err != nil {
		t.Fatal(err)
	}
	if want := `Bearer attempt-1 {"events":[{"seq":1,"event":"tool","data":{"name":"run [token] with [token]"}}]}`; sent != want {
		t.Fatal(sent)
	}
}
