package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/open-conduit/cloud/packages/client-terraform/internal/client"
)

// fakeScope is a scope in the short form, as the API keeps it.
type fakeScope struct {
	spec    map[string]any
	changed []string
	open    int
}

// problemsOf is a little of what the API finds: enough for each severity, and
// for each kind of place.
func (f *fakeAPI) problemsOf(ws *fakeWorkspace, spec map[string]any, expected client.Expected) []client.Problem {
	found := []client.Problem{}
	say := func(severity, message string, path ...any) {
		found = append(found, client.Problem{Path: path, Severity: severity, Message: message})
	}
	agents, _ := spec["agents"].(map[string]any)
	for name, a := range agents {
		agent, _ := a.(map[string]any)
		if agent["model"] == "claude-sonet-5-5" {
			say("error", "There's no model called `claude-sonet-5-5`. Did you mean `claude-sonnet-5-5`?", "agents", name, "model")
		}
		may, _ := agent["may"].([]any)
		if slices.Contains(may, any("push")) {
			say("error", "`push` is something it may do in a repository.", "agents", name, "may")
		}
		repositories, _ := agent["repositories"].([]any)
		for i, r := range repositories {
			one, _ := r.(map[string]any)
			may, _ := one["may"].([]any)
			for n, m := range may {
				if m == "pushing" {
					say("error", "`pushing` isn't something an agent may do.", "agents", name, "repositories", i, "may", n)
				}
			}
			repository, _ := one["repository"].(string)
			if ws != nil && repository != "" && ws.repos[repository] == nil && !slices.Contains(expected.Repositories, repository) {
				say("error", "This workspace doesn't have the repository "+repository+".", "agents", name, "repositories", i, "repository")
			}
		}
		handsTo, _ := agent["handsTo"].([]any)
		for i, to := range handsTo {
			var scope, other string
			_, _ = fmt.Sscanf(to.(string), "%s", &scope)
			for at, c := range scope {
				if c == '/' {
					scope, other = scope[:at], scope[at+1:]
					break
				}
			}
			if ws != nil && ws.short[scope] == nil && !slices.Contains(expected.Scopes[scope], other) {
				say("error", "This workspace has no scope "+scope+".", "agents", name, "handsTo", i)
			}
		}
	}
	scripts, _ := spec["scripts"].(map[string]any)
	for name, s := range scripts {
		if calls, ok := s.(map[string]any)["calls"].(string); ok && agents[calls] == nil {
			say("error", "This scope has no agent `"+calls+"`.", "scripts", name, "calls")
		}
	}
	triggers, _ := spec["triggers"].([]any)
	for i, t := range triggers {
		trigger, _ := t.(map[string]any)
		if agent, ok := trigger["agent"].(string); ok && agents[agent] == nil {
			say("error", "This scope has no such agent.", "triggers", i, "agent")
		} else if one, _ := agents[agent].(map[string]any); trigger["pullRequests"] != nil && one["repositories"] == nil {
			say("error", "Say which repository.", "triggers", i, "pullRequests")
		}
		if trigger["slack"] != nil && ws != nil && ws.team == "" {
			say("connect", "Slack isn't connected to this workspace yet.", "triggers", i, "slack", "channel")
		}
	}
	return found
}

func (f *fakeAPI) checkRoute(w http.ResponseWriter, body []byte) {
	var in struct {
		WorkspaceID string          `json:"workspaceId"`
		Scope       json.RawMessage `json:"scope"`
		Expected    client.Expected `json:"expected"`
	}
	_ = json.Unmarshal(body, &in)
	spec, err := client.DecodeObject(in.Scope)
	if err != nil || spec["name"] == nil {
		refuse(w, 400, "invalid_request", "body/scope Invalid input")
		return
	}
	reply(w, 200, map[string]any{"problems": f.problemsOf(f.workspaces[in.WorkspaceID], spec, in.Expected)})
}

func (f *fakeAPI) scopesRoute(w http.ResponseWriter, r *http.Request, ws *fakeWorkspace, id string, body []byte) {
	had := ws.short[id]
	answer := func(s *fakeScope) {
		// The API gives every scope its agents and a list of triggers.
		spec := map[string]any{"agents": map[string]any{}, "triggers": []any{}}
		for k, v := range s.spec {
			spec[k] = v
		}
		var url *string
		hooks := map[string]string{}
		for _, t := range spec["triggers"].([]any) {
			trigger := t.(map[string]any)
			if trigger["awsSns"] != nil {
				at := "https://hooks.example.test/sns/" + id
				url = &at
			}
			if hook, ok := trigger["webhook"].(map[string]any); ok {
				name := hook["name"].(string)
				hooks[name] = "https://hooks.example.test/webhook/" + id + "/" + name
			}
		}
		reply(w, 200, map[string]any{"id": id, "scope": spec, "changedElsewhere": append([]string{}, s.changed...),
			"awsSnsUrl": url, "webhookUrls": hooks, "applied": true, "warnings": []any{}})
	}
	switch r.Method {
	case http.MethodGet:
		if had == nil {
			refuse(w, 404, "not_found", "This workspace has no such scope.")
			return
		}
		answer(had)
	case http.MethodPut:
		var in struct {
			Scope         json.RawMessage `json:"scope"`
			Create, Force bool
		}
		_ = json.Unmarshal(body, &in)
		spec, _ := client.DecodeObject(in.Scope)
		if hasScope(ws.config, id) || (in.Create && had != nil) {
			refuse(w, 409, "scope_exists", "This workspace already has a scope "+id+".")
			return
		}
		for _, p := range f.problemsOf(ws, spec, client.Expected{}) {
			if p.Severity == "connect" {
				refuse(w, 409, "not_connected", p.Message)
			} else {
				reply(w, 422, map[string]any{"error": "scope_invalid", "message": p.Message, "problems": []client.Problem{p}})
			}
			return
		}
		if had != nil && had.open > 0 && !in.Force {
			refuse(w, 409, "work_would_end", "This would cancel 1 piece of Work that is still open.")
			return
		}
		if ws.short == nil {
			ws.short = map[string]*fakeScope{}
		}
		ws.short[id] = &fakeScope{spec: spec}
		answer(ws.short[id])
	case http.MethodDelete:
		if had != nil && had.open > 0 && r.URL.Query().Get("force") != "true" {
			refuse(w, 409, "work_would_end", "This would cancel 1 piece of Work that is still open.")
			return
		}
		delete(ws.short, id)
		reply(w, 200, map[string]any{"removed": had != nil})
	}
}
