package rabbitmq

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
		Short: "Raw request passthrough to the Management API",
		Long: `Raw request passthrough to the RabbitMQ Management API (curl
semantics).

The path is appended to the instance base URL verbatim and must start
with /, e.g.:
  muxcat rmq request GET /api/overview
  muxcat rmq request GET /api/queues/%2F
  muxcat rmq request PUT /api/users/alice --file user.json

Any completed exchange is reported as {status, headers, body} whatever
the status code; only transport failures become errors. A request body
defaults to Content-Type application/json; --content-type overrides it.
On readonly connections only GET/HEAD are allowed.
With --json, non-UTF-8 bodies use base64 and include body_encoding.
Sensitive headers such as Set-Cookie are masked. Response bodies may
contain sensitive data. Use --file - only with redirected or piped input.`,
		Args: cli.ExactArgs(2, "<method> <path>", "method", "path"),
		Example: `  muxcat rabbitmq request GET /api/whoami
  muxcat rabbitmq request GET "/api/queues/%2F?page=1&page_size=10"
  muxcat rabbitmq request PUT /api/vhosts/staging --file body.json
  echo '{}' | muxcat rmq request PUT /api/vhosts/staging --file -`,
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
					"path must start with /", "example: /api/overview")
			}

			name, conn, cl, _, err := openForCmd(cmd)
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
			resp, err := cl.exchange(cmd.Context(), method, path, body, cli.FlagString(cmd, "content-type"))
			if err != nil {
				return cl.read.RedactError(err)
			}

			result := httpclient.RawResult(resp.status, resp.headers, resp.body, cli.JSONMode(cmd))
			return cli.RenderResult(cmd, result, meta(name, start, false))
		},
	}
	c.Flags().String("file", "", "read the request body from a file (- reads stdin)")
	c.Flags().String("content-type", "", "override the request body's Content-Type (default application/json)")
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
