package provider

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// fakeAPI is the public API v1 in memory, for unit tests: two orgs, each
// with a credential; workspaces, their config documents (with a generation,
// If-Match and no-op detection, and a normalisation that adds `routes` to a
// scope without one, as a real daemon fills defaults in), and write-only
// secrets. It answers 404 for anything outside the credential's org, as the
// real one does.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	orgs       map[string]string // token → org
	workspaces map[string]*fakeWorkspace
	idem       map[string]string // org+key → workspace id
	limit      int
	// fail answers the next n requests whose "METHOD path" has the prefix
	// with the status (and Retry-After: 0).
	fail []fakeFailure
	// beforeApply runs inside a PUT config, before the generation is
	// checked: tests use it to apply "from the dashboard" in between.
	beforeApply func(ws *fakeWorkspace)
	inUse       bool
	// loseApplies applies the next n config PUTs and then answers 502, as
	// if the answer were lost on the way back.
	loseApplies int
	calls       []string
	bodies      []string
}

type fakeFailure struct {
	prefix string
	status int
	n      int
}

type fakeWorkspace struct {
	client.Workspace
	org        string
	deleted    bool
	config     map[string]any
	generation int
	secrets    map[string]string
	// short are the scopes in the short form.
	short map[string]*fakeScope
	fakeSteps
}

const (
	tokenA = "occ_orgAtoken0123456789abcdefghij"
	tokenB = "occ_orgBtoken0123456789abcdefghij"
	orgA   = "org-a"
	orgB   = "org-b"
)

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{
		t:          t,
		orgs:       map[string]string{tokenA: orgA, tokenB: orgB},
		workspaces: map[string]*fakeWorkspace{},
		idem:       map[string]string{},
		limit:      5,
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

// seed adds a workspace as sign-up makes it: a base config with platform
// settings and a scope of the dashboard's.
func (f *fakeAPI) seed(org, slug, name string) *fakeWorkspace {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws := &fakeWorkspace{
		Workspace: client.Workspace{ID: uuid(), Slug: slug, Name: name, Status: "ready", Plan: "free", CreatedAt: "2026-12-01T00:00:00Z"},
		org:       org,
		config: mustDecode(`{"version":1,"settings":{"secret_store":{"scheme":"aws-sm","config":{"prefix":"oc/t/x/"}}},` +
			`"connections":[],"scopes":[{"id":"workspace","name":"Workspace","routes":[]}]}`),
		generation: 1,
		secrets:    map[string]string{},
	}
	f.workspaces[ws.ID] = ws
	return ws
}

func (f *fakeAPI) failNext(prefix string, status, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = append(f.fail, fakeFailure{prefix: prefix, status: status, n: n})
}

func (f *fakeAPI) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeAPI) get(id string) *fakeWorkspace {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workspaces[id]
}

// edit changes a workspace's config as the dashboard would.
func (f *fakeAPI) edit(id string, fn func(doc map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ws := f.workspaces[id]
	fn(ws.config)
	ws.generation++
}

func (f *fakeAPI) scope(id, scopeID string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.workspaces[id].config["scopes"].([]any) {
		if m := s.(map[string]any); m["id"] == scopeID {
			return m
		}
	}
	return nil
}

func (f *fakeAPI) scopeIDs(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.workspaces[id].config["scopes"].([]any) {
		out = append(out, s.(map[string]any)["id"].(string))
	}
	return out
}

func refuse(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, call)
	f.bodies = append(f.bodies, string(body))
	w.Header().Set("X-Request-Id", r.Header.Get("X-Request-Id"))

	for i := range f.fail {
		if f.fail[i].n > 0 && strings.HasPrefix(call, f.fail[i].prefix) {
			f.fail[i].n--
			w.Header().Set("Retry-After", "0")
			refuse(w, f.fail[i].status, "workspace_asleep", "try again")
			return
		}
	}

	org, ok := f.orgs[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !ok {
		refuse(w, 401, "invalid_credential", "no such credential")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if call == "POST /v1/scopes/check" {
		f.checkRoute(w, body)
		return
	}
	if len(parts) < 2 || parts[0] != "v1" || parts[1] != "workspaces" {
		refuse(w, 404, "not_found", "no such route")
		return
	}
	if len(parts) == 2 {
		f.workspacesRoute(w, r, org, body)
		return
	}
	ws := f.workspaces[parts[2]]
	if ws == nil || ws.org != org || (ws.deleted && ws.Status == "gone") {
		refuse(w, 404, "not_found", "No such workspace.")
		return
	}
	switch {
	case len(parts) == 3:
		f.workspaceRoute(w, r, ws, body)
	case parts[3] == "config":
		f.configRoute(w, r, ws, body)
	case parts[3] == "scopes":
		f.scopesRoute(w, r, ws, parts[4], body)
	case parts[3] == "secrets":
		f.secretsRoute(w, r, ws, parts[4:], body)
	case f.stepsRoute(w, r, ws, parts[3:], body):
	default:
		refuse(w, 404, "not_found", "no such route")
	}
}

func (f *fakeAPI) workspacesRoute(w http.ResponseWriter, r *http.Request, org string, body []byte) {
	switch r.Method {
	case http.MethodGet:
		list := []client.Workspace{}
		for _, ws := range f.workspaces {
			if ws.org == org && !ws.deleted {
				list = append(list, ws.Workspace)
			}
		}
		reply(w, 200, map[string]any{"orgId": org, "freeRunsPaused": false, "workspaces": list})
	case http.MethodPost:
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			refuse(w, 400, "invalid_request", "Idempotency-Key is required")
			return
		}
		if id, ok := f.idem[org+key]; ok {
			w.Header().Set("Idempotent-Replayed", "true")
			reply(w, 201, f.workspaces[id].Workspace)
			return
		}
		live := 0
		for _, ws := range f.workspaces {
			if ws.org == org && !ws.deleted {
				live++
			}
		}
		if live >= f.limit {
			refuse(w, 409, "workspace_limit", fmt.Sprintf("This org has %d workspaces, the most it may have (%d).", live, f.limit))
			return
		}
		var in struct{ Name, Slug string }
		_ = json.Unmarshal(body, &in)
		if in.Slug == "" {
			in.Slug = "ws-" + uuid()[:8]
		}
		ws := &fakeWorkspace{
			Workspace:  client.Workspace{ID: uuid(), Slug: in.Slug, Name: in.Name, Status: "starting", Plan: "free", CreatedAt: "2026-12-04T00:00:00Z"},
			org:        org,
			config:     mustDecode(`{"version":1,"settings":{},"connections":[],"scopes":[{"id":"workspace","name":"Workspace","routes":[]}]}`),
			generation: 1,
			secrets:    map[string]string{},
		}
		f.workspaces[ws.ID] = ws
		f.idem[org+key] = ws.ID
		reply(w, 201, ws.Workspace)
	default:
		refuse(w, 405, "invalid_request", "method")
	}
}

func (f *fakeAPI) workspaceRoute(w http.ResponseWriter, r *http.Request, ws *fakeWorkspace, body []byte) {
	switch r.Method {
	case http.MethodGet:
		out := ws.Workspace
		if ws.Status == "starting" {
			// Ready on the read after the one that saw it starting.
			ws.Status = "ready"
		}
		if ws.deleted {
			// Gone on the read after the one that saw it stopping.
			ws.Status = "gone"
		}
		reply(w, 200, out)
	case http.MethodPatch:
		var in struct{ Name, Slug string }
		_ = json.Unmarshal(body, &in)
		if in.Name != "" {
			ws.Name = in.Name
		}
		if in.Slug != "" && in.Slug != ws.Slug {
			ws.FormerSlugs = append(ws.FormerSlugs, ws.Slug)
			ws.Slug = in.Slug
		}
		reply(w, 200, ws.Workspace)
	case http.MethodDelete:
		ws.deleted = true
		ws.Status = "stopping"
		reply(w, 202, ws.Workspace)
	}
}

func hashOf(doc map[string]any) string {
	c, _ := client.Canonical(doc)
	s := sha256.Sum256([]byte(c))
	return hex.EncodeToString(s[:])
}

// normalise fills in what a daemon would: every scope has routes.
func normalise(doc map[string]any) {
	scopes, _ := doc["scopes"].([]any)
	for _, s := range scopes {
		if m, ok := s.(map[string]any); ok {
			if _, has := m["routes"]; !has {
				m["routes"] = []any{}
			}
		}
	}
}

func (f *fakeAPI) configRoute(w http.ResponseWriter, r *http.Request, ws *fakeWorkspace, body []byte) {
	gen := strconv.Itoa(ws.generation)
	if strings.HasSuffix(r.URL.Path, "/validate") {
		// It takes anything without the word "wrong".
		if strings.Contains(string(body), `"wrong"`) {
			refuse(w, 422, "invalid_config", `the config has errors [{"code":"unknown_adapter","message":"no executor is called wrong","path":"scopes/1/bindings/0/executor"}]`)
			return
		}
		reply(w, 200, map[string]any{"valid": true, "candidateHash": "h", "result": map[string]any{}})
		return
	}
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("ETag", `"`+gen+`"`)
		reply(w, 200, map[string]any{"config": ws.config, "generation": gen, "hash": hashOf(ws.config)})
	case http.MethodPut:
		if f.beforeApply != nil {
			hook := f.beforeApply
			f.beforeApply = nil
			hook(ws)
			gen = strconv.Itoa(ws.generation)
		}
		if m := strings.Trim(r.Header.Get("If-Match"), `"`); m != "" && m != gen {
			refuse(w, 412, "generation_conflict", "The workspace's config is at generation "+gen+", not "+m+".")
			return
		}
		var in struct {
			Config json.RawMessage `json:"config"`
		}
		_ = json.Unmarshal(body, &in)
		doc, err := client.DecodeObject(in.Config)
		if err != nil {
			refuse(w, 422, "config_invalid", "not an object")
			return
		}
		normalise(doc)
		// While inUse, a scope named "in-use" can't be removed, as one with
		// live Work.
		if f.inUse && hasScope(ws.config, "in-use") && !hasScope(doc, "in-use") {
			refuse(w, 409, "scope_in_use", "The scope has Work that hasn't ended.")
			return
		}
		if hashOf(doc) == hashOf(ws.config) {
			reply(w, 200, map[string]any{"applied": false, "generation": gen, "hash": hashOf(doc)})
			return
		}
		ws.config = doc
		ws.generation++
		if f.loseApplies > 0 {
			f.loseApplies--
			refuse(w, 502, "workspace_unreachable", "lost")
			return
		}
		reply(w, 200, map[string]any{"applied": true, "generation": strconv.Itoa(ws.generation), "hash": hashOf(doc)})
	}
}

func hasScope(doc map[string]any, id string) bool {
	scopes, _ := doc["scopes"].([]any)
	for _, s := range scopes {
		if m, ok := s.(map[string]any); ok && m["id"] == id {
			return true
		}
	}
	return false
}

func (f *fakeAPI) secretsRoute(w http.ResponseWriter, r *http.Request, ws *fakeWorkspace, rest []string, body []byte) {
	if len(rest) == 0 {
		list := []client.Secret{}
		for name := range ws.secrets {
			list = append(list, client.Secret{Name: name, Reference: "stored:" + name, Store: "aws-sm", ReferencedBy: []string{}, Resolves: true})
		}
		for _, name := range ws.named {
			if _, set := ws.secrets[name]; !set {
				list = append(list, client.Secret{Name: name, Reference: "stored:" + name, Store: "aws-sm", ReferencedBy: []string{"scope"}})
			}
		}
		reply(w, 200, map[string]any{"secrets": list})
		return
	}
	name := rest[0]
	switch r.Method {
	case http.MethodPut:
		var in struct{ Value string }
		_ = json.Unmarshal(body, &in)
		ws.secrets[name] = in.Value
		reply(w, 200, client.Secret{Name: name, Reference: "stored:" + name, Store: "aws-sm"})
	case http.MethodDelete:
		if _, ok := ws.secrets[name]; !ok {
			refuse(w, 404, "not_found", "No such secret.")
			return
		}
		delete(ws.secrets, name)
		w.WriteHeader(204)
	}
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func mustDecode(s string) map[string]any {
	m, err := client.DecodeObject([]byte(s))
	if err != nil {
		panic(err)
	}
	return m
}
