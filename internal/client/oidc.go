package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Identity is a GitHub Actions job's own identity: GitHub
// signs a token saying which repository, branch and workflow the job is, and
// the API trades it, under the trust, for a credential that lasts minutes.
// The job keeps no secret, and neither token is logged or in state.
type Identity struct {
	// TrustID is the CI trust an owner or admin of the org made.
	TrustID string
	// RequestURL and RequestToken are how the job asks GitHub for a token:
	// ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN.
	RequestURL   string
	RequestToken string
}

var trustPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// NewIdentity checks what a job was given.
func NewIdentity(trustID, requestURL, requestToken string) (*Identity, error) {
	trustID = strings.ToLower(trustID)
	if !trustPattern.MatchString(trustID) {
		return nil, errors.New("the CI trust isn't an id: copy it from the dashboard's API credentials page")
	}
	if requestURL == "" || requestToken == "" {
		return nil, errors.New("this job can't ask GitHub for an identity token: give it `permissions: id-token: write` (a pull request from a fork never has it)")
	}
	return &Identity{TrustID: trustID, RequestURL: requestURL, RequestToken: requestToken}, nil
}

// exchanged is a credential an identity token was traded for, and when to
// get the next: a minute before it runs out.
type exchanged struct {
	token string
	until time.Time
}

// bearer is the credential to send: the one given, or the job's, traded for
// again when it's nearly out. A failure here is retried as the call is, each
// time with a new identity token, since one is good for a single exchange.
func (c *Client) bearer(ctx context.Context, requestID string) (string, error) {
	if c.identity == nil {
		return c.token, nil
	}
	c.exchangeMu.Lock()
	defer c.exchangeMu.Unlock()
	if c.exchanged.token != "" && time.Now().Before(c.exchanged.until) {
		return c.exchanged.token, nil
	}
	asked := time.Now()
	id, err := c.identityToken(ctx)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{"token": id})
	if err != nil {
		return "", err
	}
	path := "/v1/oidc-trusts/" + c.identity.TrustID + "/exchange"
	res, err := c.send(ctx, request{method: http.MethodPost, path: path, ok: []int{http.StatusCreated}}, c.base.JoinPath(path), payload, requestID, "")
	if err != nil {
		return "", err
	}
	got, err := decode[struct {
		Token      string `json:"token"`
		Credential struct {
			CreatedAt time.Time `json:"createdAt"`
			ExpiresAt time.Time `json:"expiresAt"`
		} `json:"credential"`
	}](res)
	if err != nil {
		return "", err
	}
	// By its lifetime, so the API's clock and this one needn't agree.
	lasts := got.Credential.ExpiresAt.Sub(got.Credential.CreatedAt)
	c.exchanged = exchanged{token: got.Token, until: asked.Add(lasts - time.Minute)}
	return got.Token, nil
}

// identityToken asks GitHub for a token meant for this trust alone.
func (c *Client) identityToken(ctx context.Context) (string, error) {
	const what = "GitHub's identity token"
	u, err := url.Parse(c.identity.RequestURL)
	if err != nil {
		return "", errors.New("ACTIONS_ID_TOKEN_REQUEST_URL isn't a URL")
	}
	q := u.Query()
	q.Set("audience", "openconduit:trust:"+c.identity.TrustID)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.identity.RequestToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &transportError{method: http.MethodGet, path: what, err: redact(err.Error(), c.identity.RequestToken)}
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", &transportError{method: http.MethodGet, path: what, err: err.Error()}
	}
	var body struct {
		Value string `json:"value"`
	}
	if res.StatusCode == http.StatusOK && json.Unmarshal(data, &body) == nil && body.Value != "" {
		return body.Value, nil
	}
	status := res.StatusCode
	if status < 400 || status >= 500 {
		// Worth another try, as the API's own 502 is.
		status = http.StatusBadGateway
	}
	return "", &Error{
		Status:  status,
		Method:  http.MethodGet,
		Path:    what,
		Code:    "id_token_unavailable",
		Message: fmt.Sprintf("GitHub didn't give this job an identity token (it answered %d)", res.StatusCode),
	}
}
