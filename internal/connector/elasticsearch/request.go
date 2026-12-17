package elasticsearch

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/connector/httpclient"
	"github.com/ravenmk2/muxcat/internal/output"
)

// validMethod checks the HTTP method enum of the request command.
func validMethod(m string) bool {
	switch m {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return true
	}
	return false
}

func newRequestCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "request <method> <path>",
		Short: "Raw request passthrough to the Elasticsearch server",
		Long: `Raw request passthrough to the Elasticsearch server (curl semantics).

The path is appended to the instance base URL verbatim and must start
with /, e.g.:
  muxcat es request GET /_cat/indices
  muxcat es request POST /my-index/_search --file query.json

Any completed exchange is reported as {status, headers, body} whatever
the status code; only transport failures become errors. On readonly
connections only GET/HEAD are allowed.

--compat <7|8> sends the versioned media type
application/vnd.elasticsearch+json;compatible-with=N (Accept, and
Content-Type when a body is present). Compatibility is honored only
across one major version: 8.x accepts compatible-with=7|8, 9.x only =8.
A mismatch surfaces as the server's 406, reported as-is.
With --json, non-UTF-8 bodies use base64 and include body_encoding.
Sensitive headers such as Set-Cookie are masked. Response bodies may
contain sensitive data. Use --file - only with redirected or piped input.`,
		Args: cli.ExactArgs(2, "<method> <path>", "method", "path"),
		Example: `  muxcat elasticsearch request GET /_cat/indices
  muxcat elasticsearch request POST /my-index/_search --file query.json
  cat bulk.ndjson | muxcat es request POST /_bulk --file -
  muxcat es request GET /_cluster/health --compat 7`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			method := strings.ToUpper(args[0])
			if !validMethod(method) {
				return output.NewError(output.CodeConfigInvalid,
					"invalid HTTP method", "valid values: GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS")
			}
			path := args[1]
			if !strings.HasPrefix(path, "/") {
				return output.NewError(output.CodeConfigInvalid,
					"path must start with /", "example: /_cat/indices")
			}
			compat := cli.FlagString(cmd, "compat")
			if compat != "" && compat != "7" && compat != "8" {
				return output.NewError(output.CodeConfigInvalid,
					"invalid --compat value: "+compat, "valid values: 7|8")
			}

			name, conn, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			// The passthrough can reach write/delete endpoints; readonly
			// connections are limited to safe methods.
			if conn.Readonly && method != "GET" && method != "HEAD" {
				return output.NewError(output.CodeReadonlyViolation,
					fmt.Sprintf("method %s is not allowed on a readonly connection", method),
					"use a writable connection (-c), or recreate the connection without --readonly")
			}

			body, err := resolveBody(cmd)
			if err != nil {
				return err
			}
			// Raw passthrough: a completed exchange is reported whatever the
			// status; only transport failures become errors.
			resp, err := cl.exchange(cmd.Context(), method, path, body, compat)
			if err != nil {
				return cl.read.RedactError(err)
			}

			result := httpclient.RawResult(resp.status, resp.headers, resp.body, cli.JSONMode(cmd))
			return cli.RenderResult(cmd, result, meta(name, start, false))
		},
	}
	c.Flags().String("file", "", "read the request body from a file (- reads stdin)")
	c.Flags().String("compat", "", "versioned media type compatibility: 7|8 (application/vnd.elasticsearch+json;compatible-with=N)")
	return c
}

// resolveBody reads the request body from --file; "-" means stdin. No flag
// means no body.
func resolveBody(cmd *cobra.Command) ([]byte, error) {
	file := cli.FlagString(cmd, "file")
	switch {
	case file == "-":
		if cli.StdinIsTerminal(cmd) {
			return nil, output.NewError(output.CodeMissingArgument,
				"--file - reads the request body from stdin, but stdin is a terminal",
				"pipe the body in, or pass a file path")
		}
		raw, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return nil, output.NewError(output.CodeGeneral,
				"cannot read request body from stdin: "+err.Error(), "")
		}
		return raw, nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, output.NewError(output.CodeGeneral,
				"cannot read body file "+file+": "+err.Error(), "")
		}
		return raw, nil
	default:
		return nil, nil
	}
}
