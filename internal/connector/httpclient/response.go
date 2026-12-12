// Package httpclient contains shared HTTP response handling.
package httpclient

import (
	"io"
	"net/http"
	"strings"

	"github.com/ravenmk2/muxcat/internal/output"
)

const maxBody = 64 << 20

// ReadBody reads one byte past the cap so a short response cannot be
// confused with a truncated one. The caller owns the response body.
func ReadBody(r io.Reader) ([]byte, error) {
	return readLimited(r, maxBody)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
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
