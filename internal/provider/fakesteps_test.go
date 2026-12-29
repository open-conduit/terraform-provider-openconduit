package provider

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// fakeSteps is what the dashboard's steps leave in a workspace, as the API
// tells of it: an installation and a Slack team are there once a person has
// connected them, which a test does by setting them.
type fakeSteps struct {
	// named are secrets the config mentions, set or not.
	named []string
	// claude are the sign-ins connected, the one in use first.
	claude []string
	// account is the GitHub account connected; empty, none is.
	account   string
	repos     map[string]*fakeRepo
	workflows bool
	// team is the Slack team; empty, none is.
	team     string
	external bool
	email    *fakeEmail
	openWork int
}

type fakeRepo struct {
	starters, authors, reads, other []string
}

type fakeEmail struct {
	answers, automatic bool
	senders, forwards  []string
	// starting is how many more reads say it's being given it.
	starting int
}

func changed(list, add, remove []string) []string {
	out := []string{}
	for _, v := range append(slices.Clone(list), add...) {
		same := func(x string) bool { return strings.EqualFold(x, v) }
		if !slices.ContainsFunc(remove, same) && !slices.ContainsFunc(out, same) {
			out = append(out, v)
		}
	}
	return out
}

func (f *fakeAPI) stepsRoute(w http.ResponseWriter, r *http.Request, ws *fakeWorkspace, at []string, body []byte) bool {
	var in struct {
		Token                         string
		Add, Remove, DeleteStartersOf []string
		ReviewAuthors                 struct{ Add, Remove []string }
		EndWork                       *bool
		Reads, Outside                []string
		Allowed, On                   bool
		Answers                       *bool
		Senders, Addresses            []string
	}
	_ = json.Unmarshal(body, &in)
	ends := in.EndWork == nil || *in.EndWork
	call := r.Method + " " + strings.Join(at, "/")
	page := "https://app.example.test/workspaces/" + ws.ID + "/"
	wouldEnd := func() bool {
		if ws.openWork == 0 {
			return false
		}
		reply(w, 409, map[string]any{"error": "work_would_end", "message": "This cancels open Work.", "openWork": ws.openWork})
		return true
	}
	claude := func() {
		var use *string
		if len(ws.claude) > 0 {
			use = &ws.claude[0]
		}
		reply(w, 200, map[string]any{"connected": use != nil, "waiting": false, "signIn": use, "signIns": append([]string{}, ws.claude...)})
	}
	email := func() {
		address := "acme-x@email.example.test"
		if ws.email == nil {
			reply(w, 200, map[string]any{"state": "off", "address": address, "alsoAnswersFor": []string{}, "senders": []string{}})
			return
		}
		state := "on"
		if ws.email.starting > 0 {
			state = "starting"
			if r.Method == http.MethodGet {
				ws.email.starting--
			}
		}
		reply(w, 200, map[string]any{"state": state, "address": address, "alsoAnswersFor": append([]string{}, ws.email.forwards...), "senders": append([]string{}, ws.email.senders...), "automatic": ws.email.automatic})
	}
	switch {
	case call == "GET claude-code":
		claude()
	case call == "PUT claude-code":
		kind := "api_key"
		if strings.HasPrefix(in.Token, "sk-ant-oat") {
			kind = "plan"
		}
		ws.claude = append([]string{kind}, changed(ws.claude, nil, []string{kind})...)
		claude()
	case call == "DELETE claude-code":
		ws.claude = changed(ws.claude, nil, []string{r.URL.Query().Get("signIn")})
		claude()

	case call == "GET github":
		installations := []any{}
		if ws.account != "" {
			names := []string{}
			for name := range ws.repos {
				names = append(names, name)
			}
			installations = append(installations, map[string]any{"id": "501", "account": ws.account, "repositories": names})
		}
		reply(w, 200, map[string]any{"dashboardUrl": page + "github", "installations": installations})
	case call == "PATCH github/installations/501/repositories":
		for _, name := range in.Add {
			if ws.repos == nil {
				ws.repos = map[string]*fakeRepo{}
				ws.workflows = true
			}
			ws.repos[name] = &fakeRepo{}
		}
		for _, name := range in.Remove {
			repo := ws.repos[name]
			if len(repo.starters)+len(repo.other)+ws.openWork > 0 && !slices.Contains(in.DeleteStartersOf, name) {
				starters := []any{}
				for _, s := range repo.starters {
					starters = append(starters, map[string]any{"id": s, "name": s})
				}
				reply(w, 409, map[string]any{"error": "starters_would_go", "message": "Confirm to go ahead.", "openWork": ws.openWork,
					"removes": []any{map[string]any{"repository": name, "starters": starters, "other": append([]string{}, repo.other...)}}})
				return true
			}
			delete(ws.repos, name)
			ws.openWork = 0
			if len(ws.repos) == 0 {
				ws.repos = nil
			}
		}
		reply(w, 200, map[string]any{})
	case call == "GET starters":
		list := []any{}
		for name, repo := range ws.repos {
			list = append(list, map[string]any{"fullName": name, "starters": append([]string{}, repo.starters...), "reviewAuthors": append([]string{}, repo.authors...)})
		}
		reply(w, 200, map[string]any{"repositories": list})
	case at[0] == "starters" && r.Method == http.MethodPatch:
		repo := ws.repos[strings.Join(at[1:], "/")]
		if len(in.Remove) > 0 && !ends && wouldEnd() {
			return true
		}
		if len(in.Remove) > 0 {
			ws.openWork = 0
		}
		repo.starters = changed(repo.starters, in.Add, in.Remove)
		repo.authors = changed(repo.authors, in.ReviewAuthors.Add, in.ReviewAuthors.Remove)
		reply(w, 200, map[string]any{"starters": repo.starters, "applied": true, "missingLabels": []string{}})
	case call == "GET github/readable-repositories":
		list := []any{}
		for name, repo := range ws.repos {
			list = append(list, map[string]any{"repository": name, "reads": append([]string{}, repo.reads...)})
		}
		reply(w, 200, map[string]any{"repositories": list})
	case strings.HasPrefix(call, "PUT github/readable-repositories/"):
		for _, name := range in.Reads {
			if ws.repos[name] == nil {
				refuse(w, 404, "repository_not_chosen", "Your workspace doesn't have "+name+".")
				return true
			}
		}
		ws.repos[strings.Join(at[2:], "/")].reads = in.Reads
		reply(w, 200, map[string]any{})
	case strings.HasSuffix(call, " github/workflow-changes"):
		if r.Method == http.MethodPut {
			if ws.repos == nil {
				refuse(w, 409, "no_repositories", "Choose the repositories your agents may work on first.")
				return true
			}
			ws.workflows = in.Allowed
		}
		var allowed *bool
		if ws.repos != nil {
			allowed = &ws.workflows
		}
		reply(w, 200, map[string]any{"allowed": allowed})

	case call == "GET slack":
		var team any
		if ws.team != "" {
			team = map[string]any{"id": "T1", "name": ws.team}
		}
		reply(w, 200, map[string]any{"dashboardUrl": page + "slack", "team": team})
	case strings.HasSuffix(call, " slack/authors"):
		if ws.team == "" {
			refuse(w, 409, "not_connected", "Slack isn't connected to this workspace.")
			return true
		}
		if r.Method == http.MethodPut {
			ws.external = slices.Contains(in.Outside, "external")
		}
		who := []string{}
		if ws.external {
			who = append(who, "external")
		}
		reply(w, 200, map[string]any{"outside": who, "unheard": []any{}})

	case call == "GET email":
		email()
	case call == "PUT email":
		if in.Answers != nil && !*in.Answers && !ends && wouldEnd() {
			return true
		}
		if ws.email == nil {
			ws.email = &fakeEmail{answers: true, starting: 2}
		}
		if in.Answers != nil {
			ws.email.answers = *in.Answers
		}
		email()
	case call == "DELETE email":
		if r.URL.Query().Get("endWork") == "false" && wouldEnd() {
			return true
		}
		ws.email, ws.openWork = nil, 0
		email()
	case call == "GET email/answers":
		reply(w, 200, map[string]any{"on": ws.email != nil && ws.email.answers})
	case at[0] == "email" && r.Method == http.MethodPut:
		switch at[1] {
		case "answers":
			if !in.On && !ends && wouldEnd() {
				return true
			}
			ws.email.answers = in.On
		case "automatic":
			ws.email.automatic = in.On
		case "senders":
			ws.email.senders = lowered(in.Senders)
		case "forwards":
			ws.email.forwards = lowered(in.Addresses)
		}
		email()
	default:
		return false
	}
	return true
}

func lowered(list []string) []string {
	out := []string{}
	for _, v := range list {
		out = append(out, sameAddress(v))
	}
	slices.Sort(out)
	return out
}
