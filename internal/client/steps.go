package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// The dashboard's own steps: Connect Claude Code, the repositories and their
// starters, who agents listen to in Slack, and Email. The platform writes and
// keeps the config each of them needs.

func step[T any](ctx context.Context, c *Client, method, path string, body any) (T, error) {
	res, err := c.do(ctx, request{method: method, path: path, body: body, ok: []int{200}})
	if err != nil {
		var none T
		return none, err
	}
	return decode[T](res)
}

// ClaudeCode is what a workspace's agents sign in to Claude with.
type ClaudeCode struct {
	Connected bool `json:"connected"`
	// Waiting is true while it's held for a workspace that is starting.
	Waiting bool `json:"waiting"`
	// SignIn is the one in use, `plan` or `api_key`.
	SignIn *string `json:"signIn"`
	// SignIns are every one connected.
	SignIns []string `json:"signIns"`
}

func claudePath(id string) string { return wsPath(id) + "/claude-code" }

func (c *Client) GetClaudeCode(ctx context.Context, workspaceID string) (ClaudeCode, error) {
	return step[ClaudeCode](ctx, c, http.MethodGet, claudePath(workspaceID), nil)
}

// ConnectClaudeCode checks a token with Anthropic, stores it, and runs the
// agents on it. It's sent once, and never read back, logged or kept.
func (c *Client) ConnectClaudeCode(ctx context.Context, workspaceID, token string) (ClaudeCode, error) {
	return step[ClaudeCode](c.Mask(ctx, token), c, http.MethodPut, claudePath(workspaceID), map[string]string{"token": token})
}

// DisconnectClaudeCode takes out one sign-in and leaves the other, if any.
func (c *Client) DisconnectClaudeCode(ctx context.Context, workspaceID, signIn string) error {
	_, err := step[ClaudeCode](ctx, c, http.MethodDelete, claudePath(workspaceID)+"?signIn="+url.QueryEscape(signIn), nil)
	return err
}

// GitHub is what a workspace has of the GitHub App.
type GitHub struct {
	// DashboardURL is where a person installs the App.
	DashboardURL  string         `json:"dashboardUrl"`
	Installations []Installation `json:"installations"`
}

// Installation is the App on one GitHub account.
type Installation struct {
	ID           string   `json:"id"`
	Account      string   `json:"account"`
	Suspended    bool     `json:"suspended"`
	SettingsURL  string   `json:"settingsUrl"`
	Repositories []string `json:"repositories"`
}

func githubPath(id string) string { return wsPath(id) + "/github" }

func (c *Client) GetGitHub(ctx context.Context, workspaceID string) (GitHub, error) {
	return step[GitHub](ctx, c, http.MethodGet, githubPath(workspaceID), nil)
}

func repositoriesPath(workspaceID, installationID string) string {
	return githubPath(workspaceID) + "/installations/" + url.PathEscape(installationID) + "/repositories"
}

// AddRepository has the workspace's agents work on a repository.
func (c *Client) AddRepository(ctx context.Context, workspaceID, installationID, repository string) error {
	_, err := step[struct{}](ctx, c, http.MethodPatch, repositoriesPath(workspaceID, installationID), map[string]any{"add": []string{repository}})
	return err
}

// RepositoryLoss is what goes with a repository.
type RepositoryLoss struct {
	Starters []string
	// Other are routes, agents and extensions that aren't a starter's.
	Other []string
	// OpenWork is how many pieces of Work it would cancel.
	OpenWork int
}

// RemoveRepository takes one out. Unless `agreed`, one with anything set up or
// Work still open stays, and what would go with it is the answer.
func (c *Client) RemoveRepository(ctx context.Context, workspaceID, installationID, repository string, agreed bool) (*RepositoryLoss, error) {
	body := map[string]any{"remove": []string{repository}}
	if agreed {
		body["deleteStartersOf"] = []string{repository}
	}
	_, err := step[struct{}](ctx, c, http.MethodPatch, repositoriesPath(workspaceID, installationID), body)
	var refused *Error
	if !agreed && errors.As(err, &refused) && refused.Code == "starters_would_go" {
		var would struct {
			Removes []struct {
				Starters []struct {
					ID string `json:"id"`
				} `json:"starters"`
				Other []string `json:"other"`
			} `json:"removes"`
			OpenWork int `json:"openWork"`
		}
		if uerr := json.Unmarshal(refused.Body, &would); uerr != nil {
			return nil, err
		}
		loss := &RepositoryLoss{OpenWork: would.OpenWork}
		for _, r := range would.Removes {
			for _, s := range r.Starters {
				loss.Starters = append(loss.Starters, s.ID)
			}
			loss.Other = append(loss.Other, r.Other...)
		}
		return loss, nil
	}
	return nil, err
}

// RepositoryStarters is what a repository has on.
type RepositoryStarters struct {
	FullName string   `json:"fullName"`
	Starters []string `json:"starters"`
	// ReviewAuthors are whose pull requests PR review takes beside the
	// team's.
	ReviewAuthors []string `json:"reviewAuthors"`
}

// GetStarters is every repository of the workspace's, with what it has on.
func (c *Client) GetStarters(ctx context.Context, workspaceID string) ([]RepositoryStarters, error) {
	out, err := step[struct {
		Repositories []RepositoryStarters `json:"repositories"`
	}](ctx, c, http.MethodGet, wsPath(workspaceID)+"/starters", nil)
	return out.Repositories, err
}

// Change is what to add to a list and what to take out of it.
type Change struct {
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
}

// Empty is a change that changes nothing.
func (c Change) Empty() bool { return len(c.Add)+len(c.Remove) == 0 }

// repoPath is `owner/name`, each part escaped.
func repoPath(repository string) string {
	owner, name, _ := strings.Cut(repository, "/")
	return url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// ChangeStarters turns starters on and off, and changes whose pull requests
// are reviewed. Unless `endWork`, one that would cancel Work still open is
// refused. It answers with the labels GitHub wouldn't create.
func (c *Client) ChangeStarters(ctx context.Context, workspaceID, repository string, starters, authors Change, endWork bool) ([]string, error) {
	out, err := step[struct {
		MissingLabels []string `json:"missingLabels"`
	}](ctx, c, http.MethodPatch, wsPath(workspaceID)+"/starters/"+repoPath(repository), map[string]any{
		"add": starters.Add, "remove": starters.Remove, "reviewAuthors": authors, "endWork": endWork,
	})
	return out.MissingLabels, err
}

// GetReads is which other repositories each repository's agents may read.
func (c *Client) GetReads(ctx context.Context, workspaceID string) (map[string][]string, error) {
	out, err := step[struct {
		Repositories []struct {
			Repository string   `json:"repository"`
			Reads      []string `json:"reads"`
		} `json:"repositories"`
	}](ctx, c, http.MethodGet, githubPath(workspaceID)+"/readable-repositories", nil)
	if err != nil {
		return nil, err
	}
	reads := map[string][]string{}
	for _, r := range out.Repositories {
		reads[strings.ToLower(r.Repository)] = r.Reads
	}
	return reads, nil
}

// SetReads chooses all of them for one repository.
func (c *Client) SetReads(ctx context.Context, workspaceID, repository string, reads []string) error {
	_, err := step[struct{}](ctx, c, http.MethodPut, githubPath(workspaceID)+"/readable-repositories/"+repoPath(repository), map[string]any{"reads": reads})
	return err
}

// GetWorkflowChanges is whether agents may change workflow files; nil with no
// repository chosen.
func (c *Client) GetWorkflowChanges(ctx context.Context, workspaceID string) (*bool, error) {
	out, err := step[struct {
		Allowed *bool `json:"allowed"`
	}](ctx, c, http.MethodGet, githubPath(workspaceID)+"/workflow-changes", nil)
	return out.Allowed, err
}

func (c *Client) SetWorkflowChanges(ctx context.Context, workspaceID string, allowed bool) error {
	_, err := step[struct{}](ctx, c, http.MethodPut, githubPath(workspaceID)+"/workflow-changes", map[string]bool{"allowed": allowed})
	return err
}

// Slack is what a workspace has of Slack.
type Slack struct {
	// DashboardURL is where a person adds the app to Slack.
	DashboardURL string `json:"dashboardUrl"`
	Team         *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
}

func slackPath(id string) string { return wsPath(id) + "/slack" }

func (c *Client) GetSlack(ctx context.Context, workspaceID string) (Slack, error) {
	return step[Slack](ctx, c, http.MethodGet, slackPath(workspaceID), nil)
}

type outside struct {
	Outside []string `json:"outside"`
}

// GetSlackAuthors is who agents listen to besides the workspace's own people,
// in Slack's words.
func (c *Client) GetSlackAuthors(ctx context.Context, workspaceID string) ([]string, error) {
	out, err := step[outside](ctx, c, http.MethodGet, slackPath(workspaceID)+"/authors", nil)
	return out.Outside, err
}

func (c *Client) SetSlackAuthors(ctx context.Context, workspaceID string, who []string) error {
	_, err := step[outside](ctx, c, http.MethodPut, slackPath(workspaceID)+"/authors", outside{Outside: who})
	return err
}

// Email is a workspace's own email.
type Email struct {
	// State is off, starting, on, stopping, updating or taken.
	State     string   `json:"state"`
	Address   *string  `json:"address"`
	Forwards  []string `json:"alsoAnswersFor"`
	Senders   []string `json:"senders"`
	Automatic bool     `json:"automatic"`
}

func emailPath(id string) string { return wsPath(id) + "/email" }

func (c *Client) GetEmail(ctx context.Context, workspaceID string) (Email, error) {
	return step[Email](ctx, c, http.MethodGet, emailPath(workspaceID), nil)
}

// TurnOnEmail turns it on. `answers` left nil, an agent answers, or it stays
// as it is where Email is on already.
func (c *Client) TurnOnEmail(ctx context.Context, workspaceID string, answers *bool, endWork bool) (Email, error) {
	body := map[string]any{"endWork": endWork}
	if answers != nil {
		body["answers"] = *answers
	}
	return step[Email](ctx, c, http.MethodPut, emailPath(workspaceID), body)
}

// TurnOffEmail is refused, unless `endWork`, with conversations still open.
func (c *Client) TurnOffEmail(ctx context.Context, workspaceID string, endWork bool) error {
	path := emailPath(workspaceID) + "?endWork=false"
	if endWork {
		path = emailPath(workspaceID)
	}
	_, err := step[Email](ctx, c, http.MethodDelete, path, nil)
	return err
}

func (c *Client) GetEmailAnswers(ctx context.Context, workspaceID string) (bool, error) {
	out, err := step[struct {
		On bool `json:"on"`
	}](ctx, c, http.MethodGet, emailPath(workspaceID)+"/answers", nil)
	return out.On, err
}

func (c *Client) SetEmailAnswers(ctx context.Context, workspaceID string, on, endWork bool) error {
	_, err := step[Email](ctx, c, http.MethodPut, emailPath(workspaceID)+"/answers", map[string]bool{"on": on, "endWork": endWork})
	return err
}

func (c *Client) SetEmailSenders(ctx context.Context, workspaceID string, senders []string) (Email, error) {
	return step[Email](ctx, c, http.MethodPut, emailPath(workspaceID)+"/senders", map[string]any{"senders": senders})
}

func (c *Client) SetEmailForwards(ctx context.Context, workspaceID string, addresses []string) (Email, error) {
	return step[Email](ctx, c, http.MethodPut, emailPath(workspaceID)+"/forwards", map[string]any{"addresses": addresses})
}

func (c *Client) SetEmailAutomatic(ctx context.Context, workspaceID string, on bool) (Email, error) {
	return step[Email](ctx, c, http.MethodPut, emailPath(workspaceID)+"/automatic", map[string]bool{"on": on})
}
