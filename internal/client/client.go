// Package client calls the public Open Conduit Cloud API, v1,
// with a machine credential.
//
// Every call is bounded: a refusal the API says to retry (429, 502, 503 and
// 504, waiting Retry-After), or a request that never got an answer, is tried
// again at most MaxRetries times, and never past the context's deadline. A
// workspace that is waking, starting or restarting is waited for by time
// instead (maxWaking): a restart takes longer than a few short waits.
// Reads, secret PUTs, DELETEs, the rename, and creates that carry an
// Idempotency-Key are safe to repeat. A config PUT isn't quite: its If-Match
// is checked first, so a retry of one that landed but lost its answer meets a
// 412, and the caller (the provider's config change) reads the config again
// and finds its own change there.
//
// Nothing here logs a request or response body, a header or the token: only
// the method, the path, the status, the attempt and the request id.
package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// DefaultEndpoint is the hosted API.
const DefaultEndpoint = "https://api.app.openconduit.net"

// maxWaking is how long one call waits, in all, for a workspace that says it's
// waking, starting or restarting. A config change can make one restart, which
// takes a couple of minutes.
const maxWaking = 10 * time.Minute

// DefaultMaxRetries is how many times a retryable call is tried again.
const DefaultMaxRetries = 8

// tokenPattern matches a machine credential wherever it appears, so a log
// line that somehow carried one would have it masked.
var tokenPattern = regexp.MustCompile(`occ_[A-Za-z0-9_\-]{8,}`)

// Config is what the client needs.
type Config struct {
	// Endpoint is the API's base URL, without /v1.
	Endpoint string
	// Token is a machine credential, `occ_…`.
	Token string
	// Identity stands in for Token in a CI job: the client trades the job's
	// own identity for credentials that last minutes (oidc.go).
	Identity *Identity
	// MaxRetries bounds the retries of one call. Zero means none.
	MaxRetries int
	// UserAgent names the caller.
	UserAgent string
	// HTTPClient is the transport; nil means a client with a 60 s timeout.
	HTTPClient *http.Client
	// Sleep waits between attempts; nil means a timer. Tests pass a fake.
	Sleep func(ctx context.Context, d time.Duration) error
	// MaxDelay caps one wait between attempts; zero means 30 s.
	MaxDelay time.Duration
}

// Client is the API's client. It's safe for concurrent use.
type Client struct {
	base       *url.URL
	token      string
	identity   *Identity
	maxRetries int
	userAgent  string
	http       *http.Client
	sleep      func(ctx context.Context, d time.Duration) error
	maxDelay   time.Duration

	orgMu    sync.Mutex
	org      string
	orgKnown bool

	exchangeMu sync.Mutex
	exchanged  exchanged
}

// New checks the config and makes a client.
func New(cfg Config) (*Client, error) {
	if cfg.Identity == nil && !strings.HasPrefix(cfg.Token, "occ_") {
		return nil, errors.New("the token isn't a machine credential: it should start occ_. Issue one as an owner or admin of the org, on the dashboard's API credentials page, and pass it as OC_API_TOKEN")
	}
	base, err := ParseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	if cfg.MaxRetries < 0 {
		return nil, errors.New("max_retries can't be negative")
	}
	c := &Client{
		base:       base,
		token:      cfg.Token,
		identity:   cfg.Identity,
		maxRetries: cfg.MaxRetries,
		userAgent:  cfg.UserAgent,
		http:       cfg.HTTPClient,
		sleep:      cfg.Sleep,
		maxDelay:   cfg.MaxDelay,
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 60 * time.Second}
	}
	if c.sleep == nil {
		c.sleep = sleepContext
	}
	if c.maxDelay == 0 {
		c.maxDelay = 30 * time.Second
	}
	if c.userAgent == "" {
		c.userAgent = "terraform-provider-openconduit"
	}
	return c, nil
}

// ParseEndpoint accepts an https URL, or http only to a loopback address
// (a local control plane), so a token is never sent in the clear.
func ParseEndpoint(raw string) (*url.URL, error) {
	if raw == "" {
		raw = DefaultEndpoint
	}
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("the endpoint %q isn't a URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("the endpoint %q may not carry credentials, a query or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, fmt.Errorf("the endpoint %q is plain http: only a loopback address may be, so the token never crosses a network in the clear", raw)
		}
	default:
		return nil, fmt.Errorf("the endpoint %q must be https", raw)
	}
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Mask makes every tflog call under ctx mask the token, and anything shaped
// like one, and the given strings (a secret's value).
func (c *Client) Mask(ctx context.Context, more ...string) context.Context {
	strs := more
	if c.token != "" {
		strs = append([]string{c.token}, more...)
	}
	if len(strs) > 0 {
		ctx = tflog.MaskLogStrings(ctx, strs...)
	}
	ctx = tflog.MaskLogRegexes(ctx, tokenPattern)
	return ctx
}

// Error is the API's refusal: `{ error, message }` and the HTTP status.
type Error struct {
	Status    int
	Code      string
	Message   string
	RequestID string
	Method    string
	Path      string
	// RetryAfter is the wait the API asked for, if any.
	RetryAfter time.Duration
	// Body is the whole refusal, for the fields only some have.
	Body []byte
	// Retried is true when this answer came to a retry: an earlier attempt
	// got no answer or a retryable one, and may have taken effect.
	Retried bool
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("%s %s: %d %s", e.Method, e.Path, e.Status, e.Code)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.RequestID != "" {
		msg += " (request " + e.RequestID + ")"
	}
	return msg
}

// IsNotFound is a 404: no such thing, or not the credential's to see. The
// API doesn't tell the two apart.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsConflict is a 412: someone applied the config in between.
func IsConflict(err error) bool { return hasStatus(err, http.StatusPreconditionFailed) }

// HasCode is a refusal with this stable code.
func HasCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

func hasStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// request is one logical call, which may be tried several times.
type request struct {
	method  string
	path    string
	headers map[string]string
	body    any
	// ok are the statuses that answer; anything else is an Error.
	ok []int
}

// response is a call's answer.
type response struct {
	status  int
	headers http.Header
	body    []byte
}

func (c *Client) do(ctx context.Context, r request) (*response, error) {
	ctx = c.Mask(ctx)
	var payload []byte
	if r.body != nil {
		var err error
		payload, err = json.Marshal(r.body)
		if err != nil {
			return nil, err
		}
	}
	requestID := "terraform-" + randomHex(12)
	// r.path is escaped already (each segment by url.PathEscape): keep it
	// as written, so a name with a space or a slash isn't escaped twice.
	u := *c.base
	escaped, query, _ := strings.Cut(r.path, "?")
	u.RawPath = c.base.EscapedPath() + escaped
	u.RawQuery = query
	unescaped, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return nil, err
	}
	u.Path = unescaped
	counted, waited := 0, time.Duration(0)
	for attempt := 0; ; attempt++ {
		res, err := c.once(ctx, r, &u, payload, requestID)
		fields := map[string]any{
			"method":     r.method,
			"path":       r.path,
			"attempt":    attempt + 1,
			"request_id": requestID,
		}
		if res != nil {
			fields["status"] = res.status
		}
		if err == nil {
			tflog.Debug(ctx, "Open Conduit API call", fields)
			return res, nil
		}
		var apiErr *Error
		if attempt > 0 && errors.As(err, &apiErr) {
			apiErr.Retried = true
		}
		wait, retry := c.retryable(err, counted)
		if !waking(err) {
			counted++
		} else if waited += wait; c.maxRetries > 0 {
			retry = waited <= maxWaking
			if !retry {
				err = fmt.Errorf("%w (gave up after waiting %s for the workspace)", err, maxWaking)
			}
		}
		if !retry {
			fields["error"] = err.Error()
			tflog.Debug(ctx, "Open Conduit API call refused", fields)
			return nil, err
		}
		fields["retry_in"] = wait.String()
		fields["error"] = err.Error()
		tflog.Info(ctx, "Open Conduit API call will be retried", fields)
		if serr := c.sleep(ctx, wait); serr != nil {
			return nil, fmt.Errorf("%w (gave up waiting to retry: %v)", err, serr)
		}
	}
}

func (c *Client) once(ctx context.Context, r request, u *url.URL, payload []byte, requestID string) (*response, error) {
	token, err := c.bearer(ctx, requestID)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, r, u, payload, requestID, token)
}

// send makes one request, with the token as its bearer if there is one.
func (c *Client) send(ctx context.Context, r request, u *url.URL, payload []byte, requestID, token string) (*response, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("X-Request-Id", requestID)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &transportError{method: r.method, path: r.path, err: redact(err.Error(), token)}
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return nil, &transportError{method: r.method, path: r.path, err: redact(err.Error(), token)}
	}
	for _, s := range r.ok {
		if res.StatusCode == s {
			return &response{status: res.StatusCode, headers: res.Header, body: data}, nil
		}
	}
	apiErr := &Error{
		Status:    res.StatusCode,
		Method:    r.method,
		Path:      r.path,
		RequestID: res.Header.Get("X-Request-Id"),
	}
	if apiErr.RequestID == "" {
		apiErr.RequestID = requestID
	}
	var refusal struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &refusal) == nil && refusal.Error != "" {
		apiErr.Code = refusal.Error
		apiErr.Body = data
		apiErr.Message = redact(refusal.Message, token)
	} else {
		apiErr.Code = strings.ToLower(strings.ReplaceAll(http.StatusText(res.StatusCode), " ", "_"))
	}
	if ra := res.Header.Get("Retry-After"); ra != "" {
		if secs, perr := strconv.Atoi(strings.TrimSpace(ra)); perr == nil && secs >= 0 {
			apiErr.RetryAfter = time.Duration(secs) * time.Second
		} else if at, perr := http.ParseTime(ra); perr == nil {
			apiErr.RetryAfter = time.Until(at)
		}
	}
	return nil, apiErr
}

// transportError is a request that got no answer: a reset, a timeout, DNS.
type transportError struct {
	method, path, err string
}

func (e *transportError) Error() string {
	return fmt.Sprintf("%s %s: no answer: %s", e.method, e.path, e.err)
}

// waking is a refusal that says the workspace will be there shortly.
func waking(err error) bool {
	return HasCode(err, "workspace_asleep") || HasCode(err, "workspace_starting")
}

func (c *Client) retryable(err error, attempt int) (time.Duration, bool) {
	if attempt >= c.maxRetries && (c.maxRetries == 0 || !waking(err)) {
		return 0, false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, false
	}
	backoff := c.backoff(attempt)
	var te *transportError
	if errors.As(err, &te) {
		return backoff, true
	}
	var e *Error
	if !errors.As(err, &e) {
		return 0, false
	}
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if e.RetryAfter > 0 {
			return min(e.RetryAfter, c.maxDelay), true
		}
		return backoff, true
	}
	return 0, false
}

// backoff is 1 s doubling, with jitter, capped at MaxDelay.
func (c *Client) backoff(attempt int) time.Duration {
	secs := math.Min(math.Pow(2, float64(attempt)), c.maxDelay.Seconds())
	d := time.Duration(secs*float64(time.Second)) + time.Duration(mathrand.Int64N(int64(500*time.Millisecond)))
	return min(d, c.maxDelay)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func redact(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, "occ_…")
	}
	return tokenPattern.ReplaceAllString(s, "occ_…")
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewIdempotencyKey makes a key for one create, reused across its retries.
func NewIdempotencyKey() string { return "terraform-" + randomHex(16) }

func decode[T any](res *response) (T, error) {
	var out T
	if err := json.Unmarshal(res.body, &out); err != nil {
		return out, fmt.Errorf("the API's answer wasn't the JSON expected: %w", err)
	}
	return out, nil
}
