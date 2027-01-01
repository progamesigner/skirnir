// Package huginn is the runner's side of Huginn's attempts API.
package huginn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MostConsumed is how many consumed steers Huginn takes in one renewal.
const MostConsumed = 100

type Attempt struct {
	ID       string    `json:"id"`
	Executor string    `json:"executor"`
	Deadline time.Time `json:"deadline"`
}

// Input is a file the run may read; the runner fetches it with the attempt token.
type Input struct {
	Blob string  `json:"blob"`
	MIME string  `json:"mime"`
	Size int64   `json:"size"`
	Name *string `json:"name"`
}

type Run struct {
	ID      string         `json:"id"`
	Kind    string         `json:"kind"`
	Payload map[string]any `json:"payload"`
	// The runs of one conversation share a key; an isolated run has its own.
	WorkspaceKey string  `json:"workspace_key"`
	SessionMode  string  `json:"session_mode"`
	Inputs       []Input `json:"inputs"`
}

// Workspace is the run's workspace key, or one of its own when Huginn sent none.
func (r Run) Workspace() string {
	if r.WorkspaceKey != "" {
		return r.WorkspaceKey
	}
	return "run:" + r.ID
}

// Alone says whether no other run shares the workspace, as with no conversation.
func (r Run) Alone() bool {
	return r.SessionMode == "isolated" || strings.HasPrefix(r.Workspace(), "run:")
}

type Claim struct {
	Attempt Attempt `json:"attempt"`
	Run     Run     `json:"run"`
	Token   string  `json:"token"`
}

// Steer is an instruction for the run under way, from someone in the conversation.
type Steer struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Lease struct {
	LeaseUntil time.Time `json:"lease_until"`
	Cancelled  bool      `json:"cancelled"`
	// Oldest first, repeated on every renewal until listed as consumed.
	Steers []Steer `json:"steers"`
}

// Reported is what Huginn made of a reported result.
type Reported struct {
	// Queued again when the attempt failed and the run may try once more.
	Run string `json:"run"`
}

func (r Reported) Ended() bool {
	return r.Run == "succeeded" || r.Run == "failed" || r.Run == "cancelled"
}

// Result is what an attempt reports.
type Result struct {
	Status     string         `json:"status"`
	Output     map[string]any `json:"output,omitempty"`
	Error      string         `json:"error,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	RetryAfter *int           `json:"retry_after,omitempty"`
	// Why it failed in Skírnir's words, for its log; the error may quote the prompt.
	Why string `json:"-"`
}

// ErrLost says Huginn no longer counts the attempt as running; its result would be refused.
var ErrLost = errors.New("the attempt no longer runs in Huginn")

// ErrBroken says Huginn failed on the request itself; the same one may never pass.
var ErrBroken = errors.New("huginn failed on the request")

// RefusedError is a request Huginn will never take as it is; sending it again does not help.
type RefusedError struct {
	Status int
	Body   string
}

func (e *RefusedError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Body) }

// ErrMissingBlob says the run's input file is gone, or the run may no longer read it.
var ErrMissingBlob = errors.New("the input is no longer in Huginn")

type Client struct {
	HTTP  *http.Client
	Base  string
	Token string
}

// How long one request may take: an API call, or moving a file of up to 20 MiB.
const (
	callTimeout     = 30 * time.Second
	transferTimeout = 10 * time.Minute
)

func New(base, token string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// NOTE: without pings, HTTP/2 keeps sending on a connection that went silent
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 15 * time.Second}
	return &Client{HTTP: &http.Client{Transport: transport}, Base: base, Token: token}
}

// Claim asks for an attempt, waiting up to `wait` seconds; nil when there is none.
func (c *Client) Claim(ctx context.Context, executors []string, wait int) (*Claim, error) {
	body := map[string]any{"executors": executors, "wait": wait}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(wait+30)*time.Second)
	defer cancel()
	response, err := c.send(ctx, http.MethodPost, "/v1/attempts", c.Token, body)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		// NOTE: only what Huginn's errors hold, for a proxy's page may be anything
		var said struct{ Error, Detail string }
		_ = json.Unmarshal(data, &said)
		return nil, fmt.Errorf("claiming answered %s: %s", response.Status, c.Hide(said.Error+" "+said.Detail, ""))
	}
	var claim Claim
	if err := json.NewDecoder(response.Body).Decode(&claim); err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	if claim.Attempt.ID == "" || claim.Run.ID == "" || claim.Token == "" {
		return nil, errors.New("claim: attempt, run or token is missing")
	}
	return &claim, nil
}

func (c *Client) Renew(ctx context.Context, claim *Claim, consumed []string) (*Lease, error) {
	if consumed == nil {
		consumed = []string{}
	}
	var lease Lease
	err := c.call(ctx, http.MethodPut, attemptPath(claim, "lease"), claim.Token,
		map[string]any{"consumed": consumed}, &lease)
	if err == nil && lease.LeaseUntil.IsZero() {
		err = errors.New("the renewal answered no lease")
	}
	return &lease, err
}

// Publish sends events and answers the highest sequence number Huginn holds.
func (c *Client) Publish(ctx context.Context, claim *Claim, events []Event) (int, error) {
	var published struct {
		Accepted int `json:"accepted"`
	}
	err := c.call(ctx, http.MethodPost, attemptPath(claim, "events"), claim.Token,
		map[string]any{"events": events}, &published)
	return published.Accepted, err
}

// Event is one entry of an attempt's stream.
type Event struct {
	Seq   int            `json:"seq"`
	Event string         `json:"event"`
	Data  map[string]any `json:"data"`
}

// Fetch copies an input file of the run into w as it arrives.
func (c *Client) Fetch(ctx context.Context, claim *Claim, blob string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()
	response, err := c.send(ctx, http.MethodGet,
		attemptPath(claim, "blobs/"+url.PathEscape(blob)), claim.Token, nil)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if response.StatusCode == http.StatusNotFound && code(data) == "RUN_BLOB_NOT_FOUND" {
			return ErrMissingBlob
		}
		return check(response, c.Hide(string(data), claim.Token))
	}
	_, err = io.Copy(w, response.Body)
	return err
}

// Attach uploads a file the run made, reading it as it goes.
func (c *Client) Attach(ctx context.Context, claim *Claim, body io.Reader, size int64, mime, name string) error {
	headers := map[string]string{"Content-Type": mime, "X-Filename": url.PathEscape(name)}
	ctx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()
	return c.call(ctx, http.MethodPost, attemptPath(claim, "blobs"), claim.Token,
		rawBody{body, size, headers}, nil)
}

func (c *Client) Report(ctx context.Context, claim *Claim, result Result) (*Reported, error) {
	var reported Reported
	err := c.call(ctx, http.MethodPut, attemptPath(claim, "result"), claim.Token, result, &reported)
	return &reported, err
}

type rawBody struct {
	reader  io.Reader
	size    int64
	headers map[string]string
}

func (c *Client) call(ctx context.Context, method, path, token string, body, into any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	response, err := c.send(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	// NOTE: a lost attempt needs no result retry even if the response body breaks off.
	if _, reporting := into.(*Reported); reporting && lost(response.StatusCode) {
		return ErrLost
	}
	// NOTE: Huginn answers small JSON; a larger body is not one of its answers
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := check(response, c.Hide(string(data), token)); err != nil {
		return err
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s %s answered no JSON: %w", method, path, err)
	}
	return nil
}

func (c *Client) send(ctx context.Context, method, path, token string, body any) (*http.Response, error) {
	var reader io.Reader
	size := int64(-1)
	headers := map[string]string{}
	switch b := body.(type) {
	case nil:
	case rawBody:
		reader, size, headers = b.reader, b.size, b.headers
	default:
		data, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		reader = strings.NewReader(c.Hide(string(data), token))
		headers["Content-Type"] = "application/json"
	}
	request, err := http.NewRequestWithContext(ctx, method, c.Base+path, reader)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		request.ContentLength = size
	}
	request.Header.Set("Authorization", "Bearer "+token)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return c.HTTP.Do(request)
}

// Hide takes the runner's and the attempt's token out of a text or JSON; call it before a cut.
func (c *Client) Hide(text, token string) string {
	for _, secret := range []string{c.Token, token} {
		if secret != "" {
			quoted, _ := json.Marshal(secret)
			text = strings.NewReplacer(secret, "[token]", string(quoted[1:len(quoted)-1]), "[token]").Replace(text)
		}
	}
	return text
}

func attemptPath(claim *Claim, rest string) string {
	return "/v1/attempts/" + url.PathEscape(claim.Attempt.ID) + "/" + rest
}

func lost(status int) bool {
	return status == http.StatusNotFound || status == http.StatusConflict
}

// check turns an answer into ErrLost, a RefusedError, a passing error, or nil.
func check(response *http.Response, body string) error {
	status := response.StatusCode
	switch {
	case lost(status):
		return fmt.Errorf("%w: %s", ErrLost, truncate(body))
	// NOTE: 408 and 429 pass with time; any other 4xx answers the same request the same way
	case status >= 400 && status < 500 && status != 408 && status != 429:
		return &RefusedError{Status: status, Body: truncate(body)}
	case status == http.StatusInternalServerError:
		return fmt.Errorf("%w: %s", ErrBroken, truncate(body))
	case status >= 300:
		return fmt.Errorf("huginn answered %s: %s", response.Status, truncate(body))
	}
	return nil
}

func code(body []byte) string {
	var found struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &found) != nil {
		return ""
	}
	return found.Error
}

func truncate(body string) string { return strings.TrimSpace(body[:min(len(body), 500)]) }
