package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// Scopes in the short form: the agents someone wants, what starts them and
// what they may do. The platform writes the rest.

// Scope is one, as it is in the workspace now.
type Scope struct {
	// Spec is the scope itself, with numbers kept exact.
	Spec map[string]any
	// ChangedElsewhere is what somebody changed that the short form has no
	// word for, by where it is in the scope's config.
	ChangedElsewhere []string
	// AWSSNSURL is where an SNS topic sends to, if a trigger takes that.
	AWSSNSURL string
	// WebhookURLs are the webhooks' URLs, by name.
	WebhookURLs map[string]string
}

// Problem is something wrong with a scope.
type Problem struct {
	// Path is the part it's about, as keys and indexes.
	Path []any `json:"path"`
	// Severity is `error`, `connect` (somebody has a step to take first) or
	// `warning`.
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// Expected is what a plan is about to make in the workspace.
type Expected struct {
	Repositories []string            `json:"repositories"`
	Scopes       map[string][]string `json:"scopes"`
	Secrets      []string            `json:"secrets"`
}

func scopePath(workspaceID, scopeID string) string {
	return wsPath(workspaceID) + "/scopes/" + url.PathEscape(scopeID)
}

func scopeFrom(res *response) (Scope, error) {
	raw, err := decode[struct {
		Scope            json.RawMessage   `json:"scope"`
		ChangedElsewhere []string          `json:"changedElsewhere"`
		AWSSNSURL        *string           `json:"awsSnsUrl"`
		WebhookURLs      map[string]string `json:"webhookUrls"`
	}](res)
	if err != nil {
		return Scope{}, err
	}
	spec, err := DecodeObject(raw.Scope)
	out := Scope{Spec: spec, ChangedElsewhere: raw.ChangedElsewhere, WebhookURLs: raw.WebhookURLs}
	if raw.AWSSNSURL != nil {
		out.AWSSNSURL = *raw.AWSSNSURL
	}
	return out, err
}

// GetScope reads one written in the short form. A 404 is one that isn't there,
// or that was written in another.
func (c *Client) GetScope(ctx context.Context, workspaceID, scopeID string) (Scope, error) {
	res, err := c.do(ctx, request{method: http.MethodGet, path: scopePath(workspaceID, scopeID), ok: []int{200}})
	if err != nil {
		return Scope{}, err
	}
	return scopeFrom(res)
}

// PutScope makes a scope or changes it. `create` refuses one that's there
// already, and `force` agrees to cancelling Work that's still open.
func (c *Client) PutScope(ctx context.Context, workspaceID, scopeID string, spec map[string]any, create, force bool) (Scope, error) {
	res, err := c.do(ctx, request{method: http.MethodPut, path: scopePath(workspaceID, scopeID), ok: []int{200},
		body: map[string]any{"scope": spec, "create": create, "force": force}})
	if err != nil {
		return Scope{}, err
	}
	return scopeFrom(res)
}

// DeleteScope removes a scope with its agents.
func (c *Client) DeleteScope(ctx context.Context, workspaceID, scopeID string, force bool) error {
	path := scopePath(workspaceID, scopeID)
	if force {
		path += "?force=true"
	}
	_, err := c.do(ctx, request{method: http.MethodDelete, path: path, ok: []int{200}})
	return err
}

// CheckScope says what's wrong with a scope without applying it. The workspace
// may be empty: there is none yet.
func (c *Client) CheckScope(ctx context.Context, workspaceID, scopeID string, spec map[string]any, expected Expected) ([]Problem, error) {
	body := map[string]any{"scopeId": scopeID, "scope": spec, "expected": expected}
	if workspaceID != "" {
		body["workspaceId"] = workspaceID
	}
	out, err := step[struct {
		Problems []Problem `json:"problems"`
	}](ctx, c, http.MethodPost, "/v1/scopes/check", body)
	return out.Problems, err
}

// ProblemsOf are the problems a refusal names, if it does.
func ProblemsOf(err error) []Problem {
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != "scope_invalid" {
		return nil
	}
	var body struct {
		Problems []Problem `json:"problems"`
	}
	if json.Unmarshal(refused.Body, &body) != nil {
		return nil
	}
	return body.Problems
}

// Diagnostic is what the workspace found wrong with a config.
type Diagnostic struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CheckConfig says what the workspace would refuse a config for.
func (c *Client) CheckConfig(ctx context.Context, workspaceID string, document map[string]any) ([]Diagnostic, error) {
	_, err := c.do(ctx, request{method: http.MethodPost, path: wsPath(workspaceID) + "/config/validate", ok: []int{200},
		body: map[string]any{"config": document}})
	var refused *Error
	if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity {
		return nil, err
	}
	// They follow what it says, as JSON.
	if at := bytes.IndexByte([]byte(refused.Message), '['); at >= 0 {
		var found []Diagnostic
		if json.Unmarshal([]byte(refused.Message[at:]), &found) == nil && len(found) > 0 {
			return found, nil
		}
	}
	return []Diagnostic{{Message: refused.Message}}, nil
}
