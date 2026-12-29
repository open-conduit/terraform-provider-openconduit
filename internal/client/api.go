package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
)

// Workspace is getWorkspace's answer.
type Workspace struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	// FormerSlugs are the slugs it had before; each still finds it.
	FormerSlugs []string `json:"formerSlugs"`
	Name        string   `json:"name"`
	CreatedAt   string   `json:"createdAt"`
	// Status is waitlisted, starting, ready, failed or stopping (and, as
	// v1 may add values, anything else).
	Status   string    `json:"status"`
	Plan     string    `json:"plan"`
	Waitlist *Waitlist `json:"waitlist"`
}

// Waitlist is a workspace's place in the free pool's queue.
type Waitlist struct {
	Position int `json:"position"`
}

// WorkspaceList is listWorkspaces' answer.
type WorkspaceList struct {
	OrgID      *string     `json:"orgId"`
	Workspaces []Workspace `json:"workspaces"`
}

// BySlug is the workspace with this slug, or the one that had it before.
func (l WorkspaceList) BySlug(slug string) (Workspace, bool) {
	for _, w := range l.Workspaces {
		if w.Slug == slug {
			return w, true
		}
	}
	for _, w := range l.Workspaces {
		if slices.Contains(w.FormerSlugs, slug) {
			return w, true
		}
	}
	return Workspace{}, false
}

func wsPath(id string) string { return "/v1/workspaces/" + url.PathEscape(id) }

// ListWorkspaces is every workspace the credential may see.
func (c *Client) ListWorkspaces(ctx context.Context) (WorkspaceList, error) {
	res, err := c.do(ctx, request{method: http.MethodGet, path: "/v1/workspaces", ok: []int{200}})
	if err != nil {
		return WorkspaceList{}, err
	}
	return decode[WorkspaceList](res)
}

// OrgID is the credential's org, read once it's been read successfully.
func (c *Client) OrgID(ctx context.Context) (string, error) {
	c.orgMu.Lock()
	defer c.orgMu.Unlock()
	if c.orgKnown {
		return c.org, nil
	}
	list, err := c.ListWorkspaces(ctx)
	if err != nil {
		return "", err
	}
	if list.OrgID != nil {
		c.org = *list.OrgID
	}
	c.orgKnown = true
	return c.org, nil
}

// GetWorkspace reads one workspace; a 404 means it's gone or not the
// credential's.
func (c *Client) GetWorkspace(ctx context.Context, id string) (Workspace, error) {
	res, err := c.do(ctx, request{method: http.MethodGet, path: wsPath(id), ok: []int{200}})
	if err != nil {
		return Workspace{}, err
	}
	return decode[Workspace](res)
}

// CreateWorkspace makes a workspace. The key makes a retry return the same
// one rather than a second.
// Its address is the closest free to its name, unless `slug` says one.
func (c *Client) CreateWorkspace(ctx context.Context, name, slug, idempotencyKey string) (Workspace, error) {
	body := map[string]string{"name": name}
	if slug != "" {
		body["slug"] = slug
	}
	res, err := c.do(ctx, request{
		method:  http.MethodPost,
		path:    "/v1/workspaces",
		headers: map[string]string{"Idempotency-Key": idempotencyKey},
		body:    body,
		ok:      []int{201},
	})
	if err != nil {
		return Workspace{}, err
	}
	return decode[Workspace](res)
}

// UpdateWorkspace changes a workspace's name, its slug or both: an empty one
// stays as it is. Its id never changes.
func (c *Client) UpdateWorkspace(ctx context.Context, id, name, slug string) (Workspace, error) {
	body := map[string]string{}
	if name != "" {
		body["name"] = name
	}
	if slug != "" {
		body["slug"] = slug
	}
	res, err := c.do(ctx, request{
		method: http.MethodPatch,
		path:   wsPath(id),
		body:   body,
		ok:     []int{200},
	})
	if err != nil {
		return Workspace{}, err
	}
	return decode[Workspace](res)
}

// DeleteWorkspace starts a workspace's destroy: it answers `stopping`, and
// the workspace is a 404 once its cell has gone.
func (c *Client) DeleteWorkspace(ctx context.Context, id string) (Workspace, error) {
	res, err := c.do(ctx, request{method: http.MethodDelete, path: wsPath(id), ok: []int{202}})
	if err != nil {
		return Workspace{}, err
	}
	return decode[Workspace](res)
}

// WorkspaceConfig is a workspace's running config, as the cell exports it.
type WorkspaceConfig struct {
	// Document is the config, decoded with numbers kept exact.
	Document map[string]any
	// Generation is the running generation: apply over it with If-Match.
	Generation string
	// Hash is the cell's hash of the config.
	Hash string
}

// GetConfig reads the running config back.
func (c *Client) GetConfig(ctx context.Context, workspaceID string) (WorkspaceConfig, error) {
	res, err := c.do(ctx, request{method: http.MethodGet, path: wsPath(workspaceID) + "/config", ok: []int{200}})
	if err != nil {
		return WorkspaceConfig{}, err
	}
	var raw struct {
		Config     json.RawMessage `json:"config"`
		Generation string          `json:"generation"`
		Hash       string          `json:"hash"`
	}
	if err := json.Unmarshal(res.body, &raw); err != nil {
		return WorkspaceConfig{}, fmt.Errorf("the API's config wasn't the JSON expected: %w", err)
	}
	doc, err := DecodeObject(raw.Config)
	if err != nil {
		return WorkspaceConfig{}, err
	}
	return WorkspaceConfig{Document: doc, Generation: raw.Generation, Hash: raw.Hash}, nil
}

// Applied is applyConfig's answer.
type Applied struct {
	// Applied is false when the config was already running.
	Applied    bool   `json:"applied"`
	Generation string `json:"generation"`
	Hash       string `json:"hash"`
}

// ApplyConfig applies a config as the next generation, only over
// `generation` (412 otherwise).
func (c *Client) ApplyConfig(ctx context.Context, workspaceID string, doc map[string]any, generation, idempotencyKey string) (Applied, error) {
	headers := map[string]string{"If-Match": `"` + generation + `"`}
	if idempotencyKey != "" {
		headers["Idempotency-Key"] = idempotencyKey
	}
	res, err := c.do(ctx, request{
		method:  http.MethodPut,
		path:    wsPath(workspaceID) + "/config",
		headers: headers,
		body:    map[string]any{"config": doc},
		ok:      []int{200},
	})
	if err != nil {
		return Applied{}, err
	}
	return decode[Applied](res)
}

// Secret is a secret's listing: never its value.
type Secret struct {
	Name         string   `json:"name"`
	Reference    string   `json:"reference"`
	Store        string   `json:"store"`
	ReferencedBy []string `json:"referencedBy"`
	Resolves     bool     `json:"resolves"`
}

// ListSecrets lists a workspace's secrets by name.
func (c *Client) ListSecrets(ctx context.Context, workspaceID string) ([]Secret, error) {
	res, err := c.do(ctx, request{method: http.MethodGet, path: wsPath(workspaceID) + "/secrets", ok: []int{200}})
	if err != nil {
		return nil, err
	}
	out, err := decode[struct {
		Secrets []Secret `json:"secrets"`
	}](res)
	return out.Secrets, err
}

// PutSecret sets a secret's value. The value is sent once and never read
// back, logged or kept.
func (c *Client) PutSecret(ctx context.Context, workspaceID, name, value string) (Secret, error) {
	ctx = c.Mask(ctx, value)
	res, err := c.do(ctx, request{
		method: http.MethodPut,
		path:   wsPath(workspaceID) + "/secrets/" + url.PathEscape(name),
		body:   map[string]string{"value": value},
		ok:     []int{200},
	})
	if err != nil {
		return Secret{}, err
	}
	return decode[Secret](res)
}

// DeleteSecret removes a secret; one already gone is a 404.
func (c *Client) DeleteSecret(ctx context.Context, workspaceID, name string) error {
	_, err := c.do(ctx, request{
		method: http.MethodDelete,
		path:   wsPath(workspaceID) + "/secrets/" + url.PathEscape(name),
		ok:     []int{204},
	})
	return err
}

// DecodeObject decodes a JSON object with its numbers kept as written.
func DecodeObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	if out == nil {
		return nil, fmt.Errorf("not a JSON object")
	}
	if dec.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return out, nil
}

// Canonical is a JSON value written with sorted keys and no spaces, so two
// equal values have equal text.
func Canonical(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return string(bytes.TrimRight(buf.Bytes(), "\n")), nil
}
