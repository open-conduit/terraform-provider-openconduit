package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const trustID = "0b1c2d3e-0000-4000-8000-0000000000d1"

// github stands in for the runner's token service: a new token each time.
func github(t *testing.T, status int) (*httptest.Server, *[]*http.Request) {
	t.Helper()
	var asked []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"value": "jwt-" + strings.Repeat("i", len(asked))})
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func minted(token string, lasts time.Duration) func(w http.ResponseWriter) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	return answer(201, map[string]any{"token": token, "credential": map[string]any{
		"createdAt": at, "expiresAt": at.Add(lasts),
	}})
}

func jobClient(t *testing.T, f *fake, gh *httptest.Server) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	id, err := NewIdentity(trustID, gh.URL+"/token?api-version=2.0", "runner-secret")
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Endpoint: srv.URL, Identity: id, MaxRetries: 2, Sleep: (&sleeps{}).sleep})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAJobsIdentityIsTradedOnceAndReused(t *testing.T) {
	gh, asked := github(t, 200)
	f := &fake{answers: []func(http.ResponseWriter){minted("occ_minted_0123456789", 15*time.Minute), answer(200, ws)}}
	c := jobClient(t, f, gh)
	for range 2 {
		if _, err := c.GetWorkspace(context.Background(), ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(*asked) != 1 || len(f.calls) != 3 {
		t.Fatalf("%d identity tokens and %d calls, want 1 and 3", len(*asked), len(f.calls))
	}
	q := (*asked)[0]
	if got := q.URL.Query(); got.Get("audience") != "openconduit:trust:"+trustID || got.Get("api-version") != "2.0" {
		t.Errorf("asked GitHub with %v", got)
	}
	if got := q.Header.Get("Authorization"); got != "Bearer runner-secret" {
		t.Errorf("GitHub got %q", got)
	}
	ex := f.calls[0]
	if ex.path != "/v1/oidc-trusts/"+trustID+"/exchange" || ex.header.Get("Authorization") != "" || !strings.Contains(ex.body, `"jwt-i"`) {
		t.Errorf("exchanged with %s %s, authorization %q", ex.path, ex.body, ex.header.Get("Authorization"))
	}
	for _, call := range f.calls[1:] {
		if got := call.header.Get("Authorization"); got != "Bearer occ_minted_0123456789" {
			t.Errorf("called with %q", got)
		}
	}
}

func TestACredentialNearlyOutIsReplacedWithANewIdentityToken(t *testing.T) {
	gh, asked := github(t, 200)
	f := &fake{answers: []func(http.ResponseWriter){
		minted("occ_first_0123456789", time.Minute), answer(200, ws),
		minted("occ_second_0123456789", 15*time.Minute), answer(200, ws),
	}}
	c := jobClient(t, f, gh)
	for range 2 {
		if _, err := c.GetWorkspace(context.Background(), ws.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(*asked) != 2 || !strings.Contains(f.calls[2].body, `"jwt-ii"`) {
		t.Fatalf("%d identity tokens, the second exchange sent %s", len(*asked), f.calls[2].body)
	}
	if got := f.calls[3].header.Get("Authorization"); got != "Bearer occ_second_0123456789" {
		t.Errorf("called with %q", got)
	}
}

func TestARefusedExchangeIsNotRetried(t *testing.T) {
	gh, _ := github(t, 200)
	f := &fake{answers: []func(http.ResponseWriter){refuse(401, "exchange_refused")}}
	_, err := jobClient(t, f, gh).GetWorkspace(context.Background(), ws.ID)
	if !HasCode(err, "exchange_refused") || len(f.calls) != 1 {
		t.Fatalf("got %v after %d calls", err, len(f.calls))
	}
}

func TestALostExchangeIsTriedAgainWithANewIdentityToken(t *testing.T) {
	gh, asked := github(t, 200)
	f := &fake{answers: []func(http.ResponseWriter){
		refuse(503, "issuer_unavailable"), minted("occ_minted_0123456789", 15*time.Minute), answer(200, ws),
	}}
	if _, err := jobClient(t, f, gh).GetWorkspace(context.Background(), ws.ID); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 2 {
		t.Errorf("%d identity tokens, want 2", len(*asked))
	}
}

func TestAnIdentityNeedsATrustAndTheRunnersToken(t *testing.T) {
	if _, err := NewIdentity("acme", "https://x.test", "t"); err == nil {
		t.Error("a trust that isn't an id was taken")
	}
	if _, err := NewIdentity(trustID, "", ""); err == nil || !strings.Contains(err.Error(), "id-token: write") {
		t.Errorf("without the runner's token: %v", err)
	}
}
