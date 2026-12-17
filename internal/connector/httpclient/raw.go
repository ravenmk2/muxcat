package httpclient

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ravenmk2/muxcat/internal/output"
)

// RawResult preserves the body of a completed HTTP exchange for request commands.
func RawResult(status int, headers map[string]string, raw []byte, jsonMode bool) *output.Result {
	validText := utf8.Valid(raw)
	isJSON := validText && strings.Contains(strings.ToLower(headers["Content-Type"]), "json") && json.Valid(raw)
	if jsonMode {
		public := make(map[string]string, len(headers))
		for name, value := range headers {
			switch strings.ToLower(name) {
			case "set-cookie", "cookie", "authorization", "proxy-authorization", "jenkins-crumb",
				"api-key", "x-api-key", "x-api-secret", "x-auth-token", "x-access-token", "x-refresh-token", "private-token":
				if value != "" {
					value = "***"
				}
			}
			public[name] = value
		}
		data := map[string]any{"status": status, "headers": public}
		switch {
		case isJSON:
			data["body"] = json.RawMessage(raw)
		case validText:
			data["body"] = string(raw)
		default:
			data["body"] = base64.StdEncoding.EncodeToString(raw)
			data["body_encoding"] = "base64"
		}
		return &output.Result{JSONData: data}
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "HTTP %d", status)
	if len(raw) > 0 {
		buf.WriteByte('\n')
		switch {
		case isJSON && bytes.TrimSpace(raw)[0] == '"':
			var s string
			_ = json.Unmarshal(raw, &s)
			buf.WriteString(s)
		case isJSON:
			_ = json.Indent(&buf, raw, "", "  ")
		default:
			buf.Write(raw)
		}
	}
	return &output.Result{Value: buf.String()}
}
