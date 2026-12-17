package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

const (
	defaultAPIBase      = "https://api.github.com"
	defaultDownloadBase = "https://github.com"
	repoOwner           = "ravenmk2"
	repoName            = "muxcat"
)

// Client talks to the GitHub releases API and download endpoints. APIBase
// and DownloadBase are fields (not constants) so tests can point them at an
// httptest server.
type Client struct {
	APIBase      string
	DownloadBase string
	HTTP         *http.Client
	// Token is an optional GitHub token (GITHUB_TOKEN env) raising the
	// anonymous API rate limit.
	Token string
	// IdleTimeout aborts a single download attempt that receives no data
	// for this long (stall detection), making the attempt retryable. Slow
	// but steadily progressing downloads are unaffected. <= 0 disables it.
	IdleTimeout time.Duration
	// Backoff returns the wait before retry number n (1-based); nil uses
	// defaultBackoff. Tests inject an instant backoff.
	Backoff func(retry int) time.Duration
}

// NewClient builds a Client with production endpoints, honoring the
// GITHUB_TOKEN environment variable.
func NewClient() *Client {
	return &Client{
		APIBase:      defaultAPIBase,
		DownloadBase: defaultDownloadBase,
		HTTP:         http.DefaultClient,
		Token:        os.Getenv("GITHUB_TOKEN"),
		IdleTimeout:  30 * time.Second,
	}
}

// Release is a GitHub release. Version is Tag without the leading "v".
type Release struct {
	Tag     string
	Version string
}

// LatestRelease tries the public latest link before spending REST API quota.
// The two endpoints have independent attempt budgets.
func (c *Client) LatestRelease(ctx context.Context, attempts int) (*Release, error) {
	if attempts == 0 {
		attempts = DefaultAttempts
	}
	// Reserve at least half the remaining command time for fallback.
	headCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		headCtx, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
		defer cancel()
	}
	base := fmt.Sprintf("%s/%s/%s/releases", c.DownloadBase, repoOwner, repoName)
	if rel, _ := c.lookup(headCtx, http.MethodHead, base+"/latest", attempts); rel != nil {
		return rel, nil
	}
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", c.APIBase, repoOwner, repoName)
	return c.lookup(ctx, http.MethodGet, url, attempts)
}

func lookupTimeout() error {
	return output.NewError(output.CodeTimeout, "timed out querying the latest GitHub release", "increase --timeout or check your network")
}

// noRetry distinguishes permanent failures from retryable failures with
// no server-specified minimum delay.
const noRetry time.Duration = -1

func (c *Client) lookup(ctx context.Context, method, url string, attempts int) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", repoName)
	timeout := 5 * time.Second
	if method == http.MethodGet {
		timeout = 10 * time.Second
		req.Header.Set("Accept", "application/vnd.github+json")
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
	}

	// Stop at the first response without changing asset download redirects.
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if client.Timeout == 0 || client.Timeout > timeout {
		client.Timeout = timeout
	}
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, lookupTimeout()
		}
		rel, delay, err := lookupOnce(&client, req.Clone(ctx))
		if err == nil {
			return rel, nil
		}
		if ctx.Err() != nil {
			return nil, lookupTimeout()
		}
		if delay == noRetry || attempt >= attempts {
			return nil, err
		}
		delay = max(delay, c.retryDelay(attempt))
		// Don't sleep through the fallback window or a rate-limit reset
		// beyond the command deadline. Preserve the server's retry hint.
		if deadline, ok := ctx.Deadline(); ok && delay >= time.Until(deadline) {
			return nil, err
		}
		if !waitRetry(ctx, delay) {
			return nil, lookupTimeout()
		}
	}
}

func lookupOnce(client *http.Client, req *http.Request) (*Release, time.Duration, error) {
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, lookupTimeout()
		}
		return nil, 0, output.NewError(output.CodeConnectFailed, "failed to reach GitHub", "check your network or proxy settings")
	}
	defer func() { _ = resp.Body.Close() }()
	if req.Method == http.MethodHead && resp.StatusCode == http.StatusFound {
		// Only accept the configured origin and exact repository path.
		location := resp.Header.Get("Location")
		if strings.HasPrefix(location, "/") {
			location = req.URL.Scheme + "://" + req.URL.Host + location
		}
		prefix := strings.TrimSuffix(req.URL.String(), "/latest") + "/tag/"
		if tag, ok := strings.CutPrefix(location, prefix); ok {
			if rel := stableRelease(tag); rel != nil {
				return rel, 0, nil
			}
		}
		return nil, noRetry, output.NewError(output.CodeConnectFailed, "unexpected GitHub release redirect", "")
	}
	if req.Method == http.MethodGet && resp.StatusCode == http.StatusOK {
		var payload struct {
			TagName string `json:"tag_name"`
		}
		err := json.NewDecoder(resp.Body).Decode(&payload)
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, lookupTimeout()
		}
		if err != nil {
			var syntax *json.SyntaxError
			var mismatch *json.UnmarshalTypeError
			if !errors.As(err, &syntax) && !errors.As(err, &mismatch) {
				return nil, 0, output.NewError(output.CodeConnectFailed, "failed to read GitHub API release response", "")
			}
		} else if rel := stableRelease(payload.TagName); rel != nil {
			return rel, 0, nil
		}
		return nil, noRetry, output.NewError(output.CodeConnectFailed, "malformed GitHub API release response", "")
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, noRetry, output.NewError(output.CodeUpgradeFailed, "no latest GitHub release found", "check the repository releases")
	}
	delay, hint := lookupRetry(req.Method, resp.StatusCode, resp.Header)
	return nil, delay, output.NewError(output.CodeConnectFailed, fmt.Sprintf("GitHub returned HTTP %d", resp.StatusCode), hint)
}

func lookupRetry(method string, status int, h http.Header) (time.Duration, string) {
	const hint = "check your network or retry later"
	if status != http.StatusForbidden && status != http.StatusTooManyRequests && status < 500 {
		return noRetry, hint
	}
	after := h.Get("Retry-After")
	if seconds, err := strconv.ParseUint(after, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second, fmt.Sprintf("retry after %d seconds", seconds)
	}
	if when, err := http.ParseTime(after); err == nil {
		return max(0, time.Until(when)), "retry after " + when.UTC().Format(time.RFC3339)
	}
	exhausted := h.Get("X-RateLimit-Remaining") == "0"
	if exhausted {
		if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > 0 {
			when := time.Unix(reset, 0).UTC()
			return max(0, time.Until(when)), "retry after " + when.Format(time.RFC3339)
		}
	}
	if status == http.StatusForbidden && !exhausted {
		return noRetry, "check access to the GitHub release"
	}
	if method == http.MethodGet && (status == http.StatusTooManyRequests || exhausted) {
		// GitHub asks API clients to wait at least a minute when a
		// rate limit has no explicit recovery time.
		return time.Minute, "retry later or set GITHUB_TOKEN to raise the rate limit"
	}
	return 0, hint
}

// DownloadAsset downloads a release asset into dest with up to attempts
// tries. Network errors, stalls (IdleTimeout without data), 5xx and 429
// are retried with exponential backoff; other 4xx fail immediately.
// onProgress (may be nil) reports bytes received and the total (0 when
// unknown).
func (c *Client) DownloadAsset(ctx context.Context, rel *Release, name string, dest *os.File, attempts int, onProgress func(received, total int64)) error {
	return c.download(ctx, rel, name, attempts, onProgress, func(body io.Reader) error {
		if err := dest.Truncate(0); err != nil {
			return output.NewError(output.CodeUpgradeFailed, err.Error(), "")
		}
		if _, err := dest.Seek(0, 0); err != nil {
			return output.NewError(output.CodeUpgradeFailed, err.Error(), "")
		}
		_, err := io.Copy(dest, body)
		return err
	})
}

// releaseChecksum reads only the small manifest, including for --check.
func (c *Client) releaseChecksum(ctx context.Context, rel *Release, asset string, attempts int) (string, error) {
	const limit = 1 << 20
	var data []byte
	err := c.download(ctx, rel, "checksums.txt", attempts, nil, func(body io.Reader) error {
		var err error
		data, err = io.ReadAll(io.LimitReader(body, limit+1))
		return err
	})
	if err != nil {
		return "", err
	}
	if len(data) > limit {
		return "", output.NewError(output.CodeUpgradeFailed, "checksums.txt is too large", "")
	}
	return checksumFor(string(data), asset)
}

func (c *Client) download(ctx context.Context, rel *Release, name string, attempts int, onProgress func(int64, int64), read func(io.Reader) error) error {
	if attempts == 0 {
		attempts = DefaultAttempts
	}
	url := fmt.Sprintf("%s/%s/%s/releases/download/%s/%s", c.DownloadBase, repoOwner, repoName, rel.Tag, name)
	var lastErr error
	made := 0
	for attempt := 1; ; attempt++ {
		if attempt > 1 {
			if !waitRetry(ctx, c.retryDelay(attempt-1)) {
				return output.NewError(output.CodeTimeout, "timed out while downloading", "increase --timeout")
			}
		}
		made++
		retryable, err := c.fetch(ctx, url, onProgress, read)
		if err == nil {
			return nil
		}
		var failure *output.Error
		if errors.As(err, &failure) {
			return output.NewError(failure.Code, fmt.Sprintf("download of %s failed after %d attempt(s): %s", name, made, failure.Message), failure.Hint)
		}
		lastErr = err
		if !retryable || attempt >= attempts {
			break
		}
	}
	return output.NewError(output.CodeConnectFailed,
		fmt.Sprintf("download failed after %d attempt(s): %s", made, lastErr),
		"check your network or proxy settings, or raise --attempts")
}

func (c *Client) retryDelay(retry int) time.Duration {
	if c.Backoff != nil {
		return c.Backoff(retry)
	}
	return defaultBackoff(retry)
}

func waitRetry(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) fetch(ctx context.Context, url string, onProgress func(int64, int64), read func(io.Reader) error) (retryable bool, err error) {
	// The attempt context is canceled either by the parent (overall
	// command timeout — not retryable) or by the stall watchdog
	// (IdleTimeout without data — retryable).
	attemptCtx := ctx
	cancel := context.CancelFunc(func() {})
	if c.IdleTimeout > 0 {
		attemptCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", repoName)

	var watchdog *time.Timer
	if c.IdleTimeout > 0 {
		watchdog = time.AfterFunc(c.IdleTimeout, cancel)
		defer watchdog.Stop()
	}
	resetWatchdog := func() {
		if watchdog != nil {
			watchdog.Reset(c.IdleTimeout)
		}
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		// Redirects to the asset CDN can contain signed query parameters.
		return c.classifyFetchError(ctx, attemptCtx, errors.New("failed to reach the release asset"))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return false, output.NewError(output.CodeUpgradeFailed, "release or asset not found (HTTP 404)", "check the version and platform")
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	resetWatchdog() // headers received; body activity keeps it alive from here
	body := io.Reader(resp.Body)
	if onProgress != nil || watchdog != nil {
		body = &readReporter{r: resp.Body, total: resp.ContentLength, fn: func(received, total int64) {
			resetWatchdog()
			if onProgress != nil {
				onProgress(received, total)
			}
		}}
	}
	if err := read(body); err != nil {
		return c.classifyFetchError(ctx, attemptCtx, err)
	}
	return false, nil
}

// classifyFetchError maps a failed attempt: parent-context cancellation is
// the overall command timeout (not retryable); attempt-context cancellation
// is the stall watchdog (retryable); anything else is a plain network error
// (retryable).
func (c *Client) classifyFetchError(ctx, attemptCtx context.Context, err error) (bool, error) {
	if ctx.Err() != nil {
		return false, output.NewError(output.CodeTimeout, "timed out while downloading", "increase --timeout")
	}
	if attemptCtx.Err() != nil {
		return true, fmt.Errorf("download stalled (no data for %s)", c.IdleTimeout)
	}
	return true, err
}

// readReporter reports read progress to fn.
type readReporter struct {
	r     io.Reader
	total int64
	n     int64
	fn    func(received, total int64)
}

func (p *readReporter) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	p.fn(p.n, p.total)
	return n, err
}

// defaultBackoff waits 500ms * 2^(retry-1) capped at 5s, with full jitter.
func defaultBackoff(retry int) time.Duration {
	d := 500 * time.Millisecond
	for i := 1; i < retry && d < 5*time.Second; i++ {
		d *= 2
	}
	if d > 5*time.Second {
		d = 5 * time.Second
	}
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d)))
}
