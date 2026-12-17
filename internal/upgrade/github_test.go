package upgrade

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

const (
	webReleases = "/dl/ravenmk2/muxcat/releases"
	apiLatest   = "/api/repos/ravenmk2/muxcat/releases/latest"
)

func TestLatestReleaseRequests(t *testing.T) {
	const path = webReleases + "/tag/v1.2.3"
	for _, tc := range []struct {
		name, location string
		status         int
		wantAPI        bool
	}{
		{"absolute", "{origin}" + path, 302, false},
		{"relative", path, 302, false},
		{"missing location", "", 302, true},
		{"unexpected response", path, 200, true},
		{"HEAD disabled", "", 405, true},
		{"wrong scheme", "https://{host}" + path, 302, true},
		{"wrong host", "https://example.com" + path, 302, true},
		{"other repository", "/dl/guest/muxcat/releases/tag/v1.2.3", 302, true},
		{"not a tag", webReleases + "/download/v1.2.3", 302, true},
		{"extra path", path + "/x", 302, true},
		{"encoded path", path + "%2Fx", 302, true},
		{"query", path + "?key=topsecret", 302, true},
		{"fragment", path + "#x", 302, true},
		{"invalid version", webReleases + "/tag/vv1.2.3", 302, true},
		{"prerelease", path + "-rc.1", 302, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var heads, api atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case webReleases + "/latest":
					heads.Add(1)
					if r.Method != http.MethodHead || r.Header.Get("Authorization") != "" {
						t.Error("expected unauthenticated HEAD")
					}
					if tc.location != "" {
						loc := strings.NewReplacer("{origin}", "http://"+r.Host, "{host}", r.Host).Replace(tc.location)
						w.Header().Set("Location", loc)
					}
					w.WriteHeader(tc.status)
				case apiLatest:
					api.Add(1)
					if heads.Load() != 1 || r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer s3cret" {
						t.Error("expected authenticated API GET after HEAD")
					}
					_, _ = fmt.Fprint(w, `{"tag_name":"v2.0.0"}`)
				default:
					t.Error("unexpected request (redirect followed)")
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := testClient(srv)
			c.Token = "s3cret"
			rel, err := c.LatestRelease(t.Context(), 3)
			if err != nil {
				t.Fatal(err)
			}
			want, count := "v1.2.3", int32(0)
			if tc.wantAPI {
				want, count = "v2.0.0", 1
			}
			if rel.Tag != want || heads.Load() != 1 || api.Load() != count {
				t.Fatalf("tag=%s, HEAD=%d, API=%d", rel.Tag, heads.Load(), api.Load())
			}
			if c.HTTP.CheckRedirect != nil {
				t.Fatal("changed shared HTTP client redirect policy")
			}
		})
	}
}

func TestLookupAttemptBudgets(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		attempts              int
		headStatus, apiStatus int
		wantHEAD, wantAPI     int32
		wantErr               bool
	}{
		{"default budgets", 0, 503, 502, 10, 10, true},
		{"custom budgets", 3, 500, 503, 3, 3, true},
		{"retries disabled", 1, 503, 500, 1, 1, true},
		{"HEAD recovers", 3, 302, 0, 3, 0, false},
		{"API recovers", 3, 503, 200, 3, 3, false},
		{"permanent failures", 3, 405, 404, 1, 1, true},
		{"forbidden without rate limit", 3, 403, 403, 1, 1, true},
		{"invalid target and tag", 3, 200, 200, 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var heads, api atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case webReleases + "/latest":
					n := heads.Add(1)
					if api.Load() != 0 || r.Header.Get("Authorization") != "" {
						t.Error("unexpected HEAD after API request or with credentials")
					}
					if tc.headStatus == 302 {
						if n < tc.wantHEAD {
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						w.Header().Set("Location", webReleases+"/tag/v1.2.3")
					}
					w.WriteHeader(tc.headStatus)
				case apiLatest:
					n := api.Add(1)
					if heads.Load() != tc.wantHEAD || r.Header.Get("Authorization") != "Bearer s3cret" {
						t.Error("API called too early or without credentials")
					}
					if tc.apiStatus == 200 && !tc.wantErr {
						if n < tc.wantAPI {
							w.Header().Set("Retry-After", "0")
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						_, _ = fmt.Fprint(w, `{"tag_name":"v1.2.3"}`)
						return
					}
					w.WriteHeader(tc.apiStatus)
					_, _ = fmt.Fprint(w, `{"tag_name":"bad"}`)
				default:
					t.Error("unexpected lookup path")
				}
			}))
			defer srv.Close()
			c := testClient(srv)
			c.Token = "s3cret"
			plan, err := Resolve(t.Context(), c, Options{Current: DevVersion, Attempts: tc.attempts})
			if (err != nil) != tc.wantErr || (err == nil && plan.Tag != "v1.2.3") {
				t.Fatalf("plan=%+v err=%v", plan, err)
			}
			if heads.Load() != tc.wantHEAD || api.Load() != tc.wantAPI {
				t.Fatalf("HEAD=%d, API=%d, want %d and %d", heads.Load(), api.Load(), tc.wantHEAD, tc.wantAPI)
			}
		})
	}
}

func TestLookupRateLimitBeyondDeadline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method == http.MethodHead {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err := testClient(srv).LatestRelease(ctx, 10)
	if err == nil || !strings.Contains(output.ToError(err).Hint, "retry after") || hits.Load() != 2 || ctx.Err() != nil {
		t.Fatalf("expected early exit with reset time, got err=%v, hits=%d", err, hits.Load())
	}
}

func TestLookupCancellationDuringBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := testClient(srv)
	c.Backoff = func(int) time.Duration {
		cancel()
		return time.Second
	}
	_, err := c.LatestRelease(ctx, 10)
	if err == nil || output.ToError(err).Code != output.CodeTimeout || hits.Load() != 1 {
		t.Fatalf("expected cancellation without API fallback, got err=%v, hits=%d", err, hits.Load())
	}
}

func TestLatestAPIErrors(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		after, reset string
		code, hint   string
	}{
		{"retry seconds", 429, "45", "1800000000", output.CodeConnectFailed, "45 seconds"},
		{"retry date", 403, "Fri, 15 Jan 2027 08:00:00 GMT", "", output.CodeConnectFailed, "2027-01-15T08:00:00Z"},
		{"reset time", 403, "topsecret", "1800000000", output.CodeConnectFailed, "2027-01-15T08:00:00Z"},
		{"no timing", 429, "", "", output.CodeConnectFailed, "GITHUB_TOKEN"},
		{"missing", 404, "", "", output.CodeUpgradeFailed, ""},
		{"invalid tag", 200, "", "", output.CodeConnectFailed, ""},
		{"API redirect", 302, "", "", output.CodeConnectFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == webReleases+"/latest" {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.URL.Path != apiLatest {
					t.Error("unexpected request after API fallback")
					return
				}
				w.Header().Set("Location", "/unexpected")
				w.Header().Set("Retry-After", tc.after)
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", tc.reset)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, `{"tag_name":"v1.2.3/../topsecret"}`)
			}))
			defer srv.Close()
			c := testClient(srv)
			c.Token = "topsecret"
			_, err := c.LatestRelease(t.Context(), 1)
			if err == nil {
				t.Fatal("expected API error")
			}
			e := output.ToError(err)
			if strings.Contains(e.Message+e.Hint, c.Token) {
				t.Fatal("leaked a secret in the API error")
			}
			if e.Code != tc.code || !strings.Contains(e.Hint, tc.hint) {
				t.Fatalf("code=%s hint=%q", e.Code, e.Hint)
			}
		})
	}
}

func TestLatestRedirectTimeout(t *testing.T) {
	var api atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			<-r.Context().Done()
			return
		}
		api.Add(1)
		_, _ = fmt.Fprint(w, `{"tag_name":"v1.2.3"}`)
	}))
	defer srv.Close()
	c := testClient(srv)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := c.LatestRelease(ctx, 10); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := c.LatestRelease(ctx, 10); err == nil || output.ToError(err).Code != output.CodeTimeout {
		t.Fatalf("expected TIMEOUT, got %v", err)
	}
	if api.Load() != 1 {
		t.Fatalf("API requests = %d, want 1", api.Load())
	}
}

func TestPinnedUpgradeRequests(t *testing.T) {
	const base = webReleases + "/download/v1.2.3/"
	name := AssetName("1.2.3", runtime.GOOS, runtime.GOARCH)
	archive := makeArchive(t, runtime.GOOS, []byte("new"))
	var manifests, assets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Error("expected unauthenticated asset GET")
		}
		switch r.URL.Path {
		case base + "checksums.txt":
			manifests.Add(1)
			_, _ = fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(archive), name)
		case base + name:
			http.Redirect(w, r, "/asset", http.StatusFound)
		case "/asset":
			assets.Add(1)
			_, _ = w.Write(archive)
		default:
			t.Error("unexpected request for a pinned release")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := testClient(srv)
	c.Token = "s3cret"
	opts := Options{Version: "v1.2.3", Current: "2.0.0", Target: filepath.Join(t.TempDir(), BinaryName(runtime.GOOS))}
	if err := os.WriteFile(opts.Target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	plan, err := Resolve(t.Context(), c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if manifests.Load() != 1 || assets.Load() != 0 || plan.UpToDate {
		t.Fatal("pinned check should only fetch checksums.txt and allow a downgrade")
	}
	if _, err := Apply(t.Context(), c, plan, opts, nil); err != nil {
		t.Fatal(err)
	}
	if manifests.Load() != 1 || assets.Load() != 1 {
		t.Fatalf("manifests=%d, assets=%d", manifests.Load(), assets.Load())
	}
}

func TestPinnedReleaseErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case webReleases + "/download/v1.0.0/checksums.txt":
			_, _ = fmt.Fprint(w, "abc  other.zip\n")
		case webReleases + "/download/v1.0.1/checksums.txt":
			_, _ = fmt.Fprint(w, "topsecret  muxcat_1.0.1_linux_amd64.tar.gz\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := testClient(srv)
	for _, version := range []string{"v1.0.0/../topsecret", "1.0.0?key=topsecret", "v", "1.2", "vv1.2.3"} {
		_, err := Resolve(t.Context(), c, Options{Version: version})
		if err == nil || output.ToError(err).Code != output.CodeConfigInvalid || strings.Contains(err.Error(), "topsecret") {
			t.Fatal("invalid version should be rejected without echoing it")
		}
	}
	if hits.Load() != 0 {
		t.Fatal("invalid version made a network request")
	}
	for _, version := range []string{"1.0.0", "1.0.1", "1.0.2"} {
		_, err := Resolve(t.Context(), c, Options{Version: version, GOOS: "linux", GOARCH: "amd64", Attempts: 3})
		if err == nil || output.ToError(err).Code != output.CodeUpgradeFailed || strings.Contains(err.Error(), "topsecret") {
			t.Fatal("missing or invalid checksums should fail without exposing the response")
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("expected one request per version, got %d", hits.Load())
	}
}
