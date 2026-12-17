package httpclient

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http/httptrace"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ravenmk2/muxcat/internal/output"
)

// ReadConfig binds a read diagnostic to the resolved connection. Secrets
// is evaluated at reporting time because authentication tokens can rotate.
type ReadConfig struct {
	Connector, Connection string
	Stderr                io.Writer
	Secrets               func() []string
}

func BasicCredential(user, password string) string {
	if password == "" {
		return ""
	}
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// RedactError only changes diagnostics. Keep response data and partial results intact.
func (c ReadConfig) RedactError(err error) error {
	if err == nil {
		return nil
	}
	e := *output.ToError(err)
	e.Message = c.redact(e.Message)
	e.Hint = c.redact(e.Hint)
	return &e
}

func (c ReadConfig) redact(s string) string {
	if c.Secrets != nil && s != "" {
		for _, sec := range c.Secrets() {
			if sec != "" {
				s = strings.ReplaceAll(s, sec, "***")
			}
		}
	}
	return s
}

// DiagnosticBody masks credentials before a status classifier truncates text.
// Never use it to transform a raw response or query result.
func (c ReadConfig) DiagnosticBody(body []byte) []byte {
	return []byte(c.redact(string(body)))
}

type disconnect struct {
	structured *output.Error
	reason     string
}

func (e *disconnect) Error() string { return e.structured.Error() }
func (e *disconnect) Unwrap() error { return e.structured }

// TransportError marks only disconnects on replayable reads. The underlying
// URL (which may contain query credentials) is not attached to the error.
func TransportError(classified *output.Error, cause error, read bool) error {
	if read {
		switch {
		case errors.Is(cause, io.EOF), errors.Is(cause, io.ErrUnexpectedEOF):
			return &disconnect{classified, "EOF"}
		case errors.Is(cause, syscall.ECONNRESET), runtime.GOOS == "windows" && errors.Is(cause, syscall.Errno(10054)):
			return &disconnect{classified, "connection_reset"}
		}
	}
	return classified
}

// Read retries once, before the first response byte, within the original
// timeout. Each invocation rebuilds the request with the same body.
func Read[T any](ctx context.Context, config ReadConfig, timeout time.Duration, extra string, call func(context.Context) (*T, error), ids func(*T) string) (*T, error) {
	start := time.Now()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	// net/http may already replay a GET when a pooled connection breaks.
	// Count reconnects before a response, excluding redirects and login calls
	// that received their own response, and share the application retry budget.
	var connected, received atomic.Bool
	var replays atomic.Int32
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			hadResponse := received.Swap(false)
			if connected.Swap(true) && !hadResponse {
				replays.Add(1)
			}
		},
		GotFirstResponseByte: func() { received.Store(true) },
	}
	ctx = httptrace.WithClientTrace(ctx, trace)
	r, err := call(ctx)
	reason := "transport_replay"
	retries := int(replays.Load())
	var first *disconnect
	if retries == 0 && r == nil && !received.Load() && ctx.Err() == nil && errors.As(err, &first) {
		reason = first.reason
		connected.Store(false)
		r, err = call(ctx)
		retries = 1 + int(replays.Load())
	}
	if err == nil && retries == 0 {
		return r, nil
	}
	m := output.Meta{Connector: config.Connector, Connection: config.Connection, ElapsedMS: time.Since(start).Milliseconds()}
	details := fmt.Sprintf("connection=%q elapsed_ms=%d retries=%d", config.Connection, m.ElapsedMS, retries) + extra
	if retries > 0 {
		details += " retry_reason=" + reason
	}
	if r != nil {
		details += ids(r)
	}
	if err != nil {
		e := *output.ToError(err)
		e.Meta = m
		e.Message += " (" + details + ")"
		return r, config.RedactError(&e)
	}
	if config.Stderr != nil {
		_, _ = fmt.Fprintln(config.Stderr, config.redact("Read succeeded after retry ("+details+")"))
	}
	return r, nil
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,128}$`)

func IDs(headers map[string]string, trace, request string) string {
	var details string
	for _, field := range []struct {
		name   string
		values []string
	}{
		{"trace_id", []string{trace, headers["X-Trace-Id"], headers["Trace-Id"]}},
		{"request_id", []string{request, headers["X-Request-Id"], headers["Request-Id"], headers["X-Opaque-Id"]}},
	} {
		for _, v := range field.values {
			if safeID.MatchString(v) {
				details += " " + field.name + "=" + v
				break
			}
		}
	}
	return details
}
