package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const token = "occ_testtoken0123456789abcdef"

type call struct {
	method, path string
	header       http.Header
	body         string
}

// fake answers each request with the next of `answers`, recording it.
type fake struct {
	mu      sync.Mutex
	calls   []call
	answers []func(w http.ResponseWriter)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := new(strings.Builder)
	if r.Body != nil {
		buf := make([]byte, 1<<16)
		n, _ := r.Body.Read(buf)
		b.Write(buf[:n])
	}
	f.calls = append(f.calls, call{method: r.Method, path: r.URL.RequestURI(), header: r.Header.Clone(), body: b.String()})
	i := len(f.calls) - 1
	if i >= len(f.answers) {
		i = len(f.answers) - 1
	}
	f.answers[i](w)
}

func answer(status int, body any, headers ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}
}

func refuse(status int, code string, headers ...string) func(w http.ResponseWriter) {
	return answer(status, map[string]string{"error": code, "message": "because"}, headers...)
}

type sleeps struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits = append(s.waits, d)
	return nil
}

func newClient(t *testing.T, f *fake, retries int) (*Client, *sleeps) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s := &sleeps{}
	c, err := New(Config{Endpoint: srv.URL, Token: token, MaxRetries: retries, Sleep: s.sleep})
	if err != nil {
		t.Fatal(err)
	}
	return c, s
}

var ws = Workspace{ID: "6f1c1f9e-8d0a-4a51-9b1c-2a5d7c1e0f00", Slug: "acme", Name: "Acme", Status: "ready", Plan: "free"}

func TestRetriesWhatTheAPISaysToAndWaitsRetryAfter(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){
		refuse(503, "workspace_asleep", "Retry-After", "7"),
		refuse(429, "rate_limited", "Retry-After", "2"),
		refuse(502, "workspace_unreachable"),
		answer(200, ws),
	}}
	c, s := newClient(t, f, 5)
	got, err := c.GetWorkspace(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Acme" || len(f.calls) != 4 {
		t.Fatalf("got %+v after %d calls", got, len(f.calls))
	}
	if s.waits[0] != 7*time.Second || s.waits[1] != 2*time.Second {
		t.Fatalf("waits %v: Retry-After not honoured", s.waits)
	}
	// One logical call is one request id, every attempt.
	id := f.calls[0].header.Get("X-Request-Id")
	for _, c := range f.calls {
		if c.header.Get("X-Request-Id") != id {
			t.Fatalf("request id changed between attempts")
		}
	}
}

func TestRetriesAreBounded(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){refuse(502, "workspace_unreachable", "Retry-After", "1")}}
	c, _ := newClient(t, f, 3)
	_, err := c.GetConfig(context.Background(), ws.ID)
	var e *Error
	if !errors.As(err, &e) || e.Code != "workspace_unreachable" {
		t.Fatalf("err %v", err)
	}
	if len(f.calls) != 4 {
		t.Fatalf("%d calls, want 1 and 3 retries", len(f.calls))
	}
}

// A restart takes minutes, more than a few short waits: a workspace that says
// it's on its way is waited for by time, and not without end.
func TestAWakingWorkspaceIsWaitedForByTime(t *testing.T) {
	asleep := refuse(503, "workspace_asleep", "Retry-After", "5")
	answers := []func(http.ResponseWriter){}
	for range 30 {
		answers = append(answers, asleep)
	}
	f := &fake{answers: append(answers, answer(200, ws))}
	c, _ := newClient(t, f, 3)
	if _, err := c.GetWorkspace(context.Background(), ws.ID); err != nil {
		t.Fatal(err)
	}

	f = &fake{answers: []func(http.ResponseWriter){asleep}}
	c, s := newClient(t, f, 3)
	_, err := c.GetWorkspace(context.Background(), ws.ID)
	if !HasCode(err, "workspace_asleep") {
		t.Fatalf("err %v", err)
	}
	var waited time.Duration
	for _, w := range s.waits {
		waited += w
	}
	if waited > maxWaking || waited < maxWaking-10*time.Second {
		t.Fatalf("waited %v, want about %v", waited, maxWaking)
	}

	// With no retries asked for, it doesn't wait.
	f = &fake{answers: []func(http.ResponseWriter){asleep}}
	c, _ = newClient(t, f, 0)
	if _, err := c.GetWorkspace(context.Background(), ws.ID); err == nil || len(f.calls) != 1 {
		t.Fatalf("%d calls, err %v", len(f.calls), err)
	}
}

func TestAQueryIsSentAsOne(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){answer(200, map[string]any{"signIns": []string{}})}}
	c, _ := newClient(t, f, 0)
	if err := c.DisconnectClaudeCode(context.Background(), ws.ID, "plan"); err != nil {
		t.Fatal(err)
	}
	if got := f.calls[0].path; got != "/v1/workspaces/"+ws.ID+"/claude-code?signIn=plan" {
		t.Fatalf("asked for %s", got)
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){refuse(429, "rate_limited", "Retry-After", "3600"), answer(200, ws)}}
	c, s := newClient(t, f, 2)
	if _, err := c.GetWorkspace(context.Background(), ws.ID); err != nil {
		t.Fatal(err)
	}
	if s.waits[0] != 30*time.Second {
		t.Fatalf("waited %v", s.waits[0])
	}
}

func TestRefusalsAreNotRetried(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 409, 412, 422} {
		f := &fake{answers: []func(http.ResponseWriter){refuse(status, "nope")}}
		c, _ := newClient(t, f, 5)
		_, err := c.GetWorkspace(context.Background(), ws.ID)
		var e *Error
		if !errors.As(err, &e) || e.Status != status || e.Code != "nope" || e.Message != "because" {
			t.Fatalf("%d: err %v", status, err)
		}
		if len(f.calls) != 1 {
			t.Fatalf("%d: retried", status)
		}
	}
	if !IsNotFound(&Error{Status: 404}) || !IsConflict(&Error{Status: 412}) {
		t.Fatal("helpers")
	}
}

func TestAConnectionThatDropsIsRetried(t *testing.T) {
	n := 0
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
			return
		}
		answer(201, ws)(w)
	}))
	t.Cleanup(srv.Close)
	s := &sleeps{}
	c, _ := New(Config{Endpoint: srv.URL, Token: token, MaxRetries: 2, Sleep: s.sleep})
	got, err := c.CreateWorkspace(context.Background(), "Acme", "", "key-1")
	if err != nil || got.ID != ws.ID || n != 2 {
		t.Fatalf("got %v %v after %d", got, err, n)
	}
}

func TestCreateSendsOneIdempotencyKeyOnEveryAttempt(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){refuse(502, "workspace_unreachable"), answer(201, ws)}}
	c, _ := newClient(t, f, 2)
	if _, err := c.CreateWorkspace(context.Background(), "Acme", "", "terraform-abc"); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls {
		if call.header.Get("Idempotency-Key") != "terraform-abc" {
			t.Fatalf("key %q", call.header.Get("Idempotency-Key"))
		}
	}
}

func TestApplySendsIfMatch(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){answer(200, Applied{Applied: true, Generation: "8", Hash: "h"})}}
	c, _ := newClient(t, f, 0)
	got, err := c.ApplyConfig(context.Background(), ws.ID, map[string]any{"version": 1}, "7", "")
	if err != nil || !got.Applied {
		t.Fatal(err)
	}
	if f.calls[0].header.Get("If-Match") != `"7"` || f.calls[0].method != "PUT" {
		t.Fatalf("%+v", f.calls[0])
	}
}

func TestTheTokenIsSentOnlyAsABearer(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){answer(200, ws)}}
	c, _ := newClient(t, f, 0)
	if _, err := c.GetWorkspace(context.Background(), ws.ID); err != nil {
		t.Fatal(err)
	}
	if f.calls[0].header.Get("Authorization") != "Bearer "+token {
		t.Fatal("no bearer")
	}
	if strings.Contains(f.calls[0].path, token) {
		t.Fatal("token in the path")
	}
}

func TestAnErrorNeverCarriesTheToken(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){answer(400, map[string]string{"error": "invalid_request", "message": "bad " + token + " and occ_someoneelses0123456789"})}}
	c, _ := newClient(t, f, 0)
	_, err := c.GetWorkspace(context.Background(), ws.ID)
	if err == nil || strings.Contains(err.Error(), "occ_test") || strings.Contains(err.Error(), "occ_someone") {
		t.Fatalf("err %v", err)
	}
}

func TestPutSecretSendsTheValueOnlyInTheBody(t *testing.T) {
	f := &fake{answers: []func(http.ResponseWriter){answer(200, Secret{Name: "gh", Reference: "stored:gh", Store: "aws-sm"})}}
	c, _ := newClient(t, f, 0)
	if _, err := c.PutSecret(context.Background(), ws.ID, "gh", "s3cret-value"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.calls[0].body, "s3cret-value") || strings.Contains(f.calls[0].path, "s3cret") {
		t.Fatalf("%+v", f.calls[0])
	}
}

func TestEndpoints(t *testing.T) {
	ok := []string{"", "https://api.app.openconduit.net", "https://api.example.com/", "http://127.0.0.1:3000", "http://localhost:8080", "http://[::1]:1"}
	for _, e := range ok {
		if _, err := ParseEndpoint(e); err != nil {
			t.Errorf("%q: %v", e, err)
		}
	}
	bad := []string{"http://api.app.openconduit.net", "ftp://x", "https://user:pw@x", "https://x?y=1", "not a url"}
	for _, e := range bad {
		if _, err := ParseEndpoint(e); err == nil {
			t.Errorf("%q accepted", e)
		}
	}
	if _, err := New(Config{Token: "sk_live_x"}); err == nil {
		t.Error("a token that isn't occ_ was accepted")
	}
}

func TestCanonical(t *testing.T) {
	a, _ := DecodeObject([]byte(`{"b":1.50,"a":{"y":[1,2],"x":"<&>"}}`))
	got, err := Canonical(a)
	if err != nil || got != `{"a":{"x":"<&>","y":[1,2]},"b":1.50}` {
		t.Fatalf("%s %v", got, err)
	}
	if _, err := DecodeObject([]byte(`[1]`)); err == nil {
		t.Fatal("array accepted")
	}
	if _, err := DecodeObject([]byte(`{} {}`)); err == nil {
		t.Fatal("two values accepted")
	}
}

func TestNamesAreEscapedOnce(t *testing.T) {
	var raw []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw = append(raw, r.URL.EscapedPath())
		answer(200, Secret{Name: "a b/c", Reference: "stored:a b/c", Store: "aws-sm"})(w)
	}))
	t.Cleanup(srv.Close)
	c, _ := New(Config{Endpoint: srv.URL + "/base", Token: token})
	if _, err := c.PutSecret(context.Background(), ws.ID, "a b/c", "v"); err != nil {
		t.Fatal(err)
	}
	want := "/base/v1/workspaces/" + ws.ID + "/secrets/a%20b%2Fc"
	if raw[0] != want {
		t.Fatalf("path %s, want %s", raw[0], want)
	}
}

func TestBackoffIsCappedForAnyAttempt(t *testing.T) {
	c, _ := New(Config{Token: token, MaxRetries: 1000})
	for _, attempt := range []int{0, 5, 34, 64, 999} {
		d := c.backoff(attempt)
		if d <= 0 || d > 30*time.Second {
			t.Fatalf("attempt %d: %v", attempt, d)
		}
	}
}
