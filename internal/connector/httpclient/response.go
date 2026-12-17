// Package httpclient contains shared HTTP response handling.
package httpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

const maxBody = 64 << 20

// CheckLoginStatus deliberately takes no response body. Even an error
// response from a login endpoint may contain a token or echoed password.
func CheckLoginStatus(status int) error {
	if status >= 200 && status < 300 {
		return nil
	}
	message := fmt.Sprintf("login failed (HTTP %d)", status)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return output.NewError(output.CodeAuthFailed, message, "check the connection's username/password")
	}
	return output.NewError(output.CodeQueryError, message, "check the server URL and login endpoint")
}

// ReadBody reads one byte past the cap so a short response cannot be
// confused with a truncated one. The caller owns the response body.
func ReadBody(r io.Reader) ([]byte, error) {
	return readLimited(r, maxBody)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		var timeout net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
			return nil, output.NewError(output.CodeTimeout, "timed out reading HTTP response", "check the server and --timeout; verify writes before retrying")
		}
		return nil, output.NewError(output.CodeQueryError, "failed to read response", "check the connection and retry")
	}
	if int64(len(data)) > limit {
		return nil, output.NewError(output.CodeQueryError, "HTTP response exceeds the 64 MiB limit", "narrow the request or use pagination")
	}
	return data, nil
}

func FlattenHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = strings.Join(v, ", ")
	}
	return out
}
