package jenkins

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

// defaultLogTail is the number of log lines kept when --full is not passed
// and the global --limit flag was not set explicitly.
const defaultLogTail = 200

func newBuildCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "build",
		Short: "Inspect and control Jenkins builds",
		Long: `Inspect the builds of a job: list build history, show one
build's details (parameters, causes, artifacts, changelog), read its
console log (tail by default, --follow streams a running build), or
abort a running build with stop. The build is addressed by number or
by alias: last, lastSuccessful, lastFailed, lastCompleted. Formatted
build timestamps include milliseconds and the local UTC offset.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newBuildLsCmd(), newBuildShowCmd(), newBuildLogCmd(), newBuildStopCmd())
	return c
}

func newBuildLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls <job>",
		Short: "List a job's build history (GET /job/.../api/json?tree=builds[...])",
		Args:  cli.ExactArgs(1, "<job>", "job"),
		Example: `  muxcat jenkins build ls my-job
  muxcat jenkins build ls my-job --limit 20
  muxcat jenkins build ls team/backend/deploy --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET",
				jobPath(args[0])+"/api/json?tree=builds[number,result,timestamp,duration,url,building]", nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}
			var rows [][]any
			if m, ok := raw.(map[string]any); ok {
				if builds, ok := m["builds"].([]any); ok {
					for _, item := range builds {
						b, ok := item.(map[string]any)
						if !ok {
							continue
						}
						result := str(b["result"])
						if building, _ := b["building"].(bool); building {
							result = "BUILDING"
						}
						rows = append(rows, []any{
							b["number"], result, formatTS(b["timestamp"]),
							formatDuration(b["duration"]), str(b["url"]),
						})
					}
				}
			}
			rows, truncated := output.ApplyLimit(rows, cli.FlagLimit(cmd))
			return cli.RenderResult(cmd, &output.Result{
				Columns:  []string{"number", "result", "timestamp", "duration", "url"},
				Rows:     rows,
				JSONData: raw,
			}, meta(name, start, truncated))
		},
	}
}

func newBuildShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <job> <n|alias>",
		Short: "Show build details, including changes from all Pipeline checkouts",
		Args:  cli.ExactArgs(2, "<job> <n|alias>", "job", "n|alias"),
		Example: `  muxcat jenkins build show my-job 42
  muxcat jenkins build show my-job last
  muxcat jenkins build show team/backend/deploy lastFailed --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			ref, err := buildRef(args[1])
			if err != nil {
				return err
			}
			resp, err := cl.do(cmd.Context(), "GET",
				jobPath(args[0])+"/"+ref+"/api/json?tree="+buildShowTree, nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}
			m, _ := raw.(map[string]any)
			result := str(m["result"])
			if building, _ := m["building"].(bool); building {
				result = "BUILDING"
			}
			params, causes := buildActions(m["actions"])
			value := map[string]any{
				"job":          args[0],
				"number":       m["number"],
				"display_name": str(m["displayName"]),
				"description":  str(m["description"]),
				"result":       result,
				"timestamp":    formatTS(m["timestamp"]),
				"duration":     formatDuration(m["duration"]),
				"url":          str(m["url"]),
				"parameters":   params,
				"causes":       causes,
				"artifacts":    artifacts(m["artifacts"]),
				"changes":      buildChanges(m),
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:    textValue(value),
				JSONData: value,
				Syntax:   "yaml",
			}, meta(name, start, false))
		},
	}
}

// buildShowTree fetches the build detail; parameters carry their _class so
// password-typed values can be masked.
const buildShowTree = "number,displayName,description,result,building,timestamp,duration,url," +
	"actions[parameters[name,value,_class],causes[shortDescription]]," +
	"artifacts[fileName,relativePath,size],changeSet[items[msg,author[fullName]]],changeSets[items[msg,author[fullName]]]"

// sensitiveParamRe matches build parameter names that typically carry
// credentials; their values are masked as *** in output.
var sensitiveParamRe = regexp.MustCompile(`(?i)password|secret|token|key|credential`)

// buildActions extracts build parameters and causes from the actions list.
// Parameter values that look like credentials (by name or by parameter
// class) are masked as ***; an empty value stays empty so it remains
// possible to tell whether it was set.
func buildActions(v any) ([]map[string]any, []string) {
	actions, _ := v.([]any)
	var params []map[string]any
	var causes []string
	for _, item := range actions {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ps, ok := a["parameters"].([]any); ok {
			for _, p := range ps {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				pname := str(pm["name"])
				val := valueString(pm["value"])
				if val != "" && (sensitiveParamRe.MatchString(pname) ||
					sensitiveParamRe.MatchString(str(pm["_class"]))) {
					val = "***"
				}
				params = append(params, map[string]any{"name": pname, "value": val})
			}
		}
		if cs, ok := a["causes"].([]any); ok {
			for _, c := range cs {
				if cm, ok := c.(map[string]any); ok {
					causes = append(causes, str(cm["shortDescription"]))
				}
			}
		}
	}
	return params, causes
}

// artifacts flattens the artifact list for display.
func artifacts(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, map[string]any{
				"file": str(m["fileName"]),
				"path": str(m["relativePath"]),
				"size": m["size"],
			})
		}
	}
	return out
}

// Pipeline builds may have a separate change set for each checkout.
func buildChanges(build map[string]any) []string {
	sets, _ := build["changeSets"].([]any)
	var changes []string
	for _, set := range sets {
		changes = append(changes, changeSet(set)...)
	}
	if len(changes) == 0 {
		return changeSet(build["changeSet"])
	}
	return changes
}

// changeSet summarizes the changelog as "author: message" entries.
func changeSet(v any) []string {
	cs, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	items, _ := cs["items"].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		author := ""
		if a, ok := m["author"].(map[string]any); ok {
			author = str(a["fullName"])
		}
		msg := str(m["msg"])
		if author != "" {
			out = append(out, author+": "+msg)
		} else {
			out = append(out, msg)
		}
	}
	return out
}

func newBuildLogCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "log <job> <n|alias>",
		Short: "Read a build's console log (tail by default; --full for all; --follow streams)",
		Long: `Read a build's console log via the progressiveText endpoint.
By default only the last 200 lines are shown (the global --limit flag
overrides the count; --limit 0 or --full prints everything). --follow
keeps polling the start-offset form of the endpoint and streams new
chunks as the build produces them, until the build's log is complete
(--wait-timeout bounds the follow). Output model: text modes stream
chunks to stdout as they arrive; --json cannot stream, so it collects
everything and emits a single envelope with the complete log at the
end. JSON keeps the log free of display markers. Binary logs carry
log_encoding=base64. Follow pins a build alias to its initial number.
Failed follow requests include collected data in the error envelope.`,
		Args: cli.ExactArgs(2, "<job> <n|alias>", "job", "n|alias"),
		Example: `  muxcat jenkins build log my-job last
  muxcat jenkins build log my-job 42 --limit 500
  muxcat jenkins build log my-job last --full
  muxcat jenkins build log my-job last --follow`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			ref, err := buildRef(args[1])
			if err != nil {
				return err
			}
			path := jobPath(args[0])
			follow := cli.FlagBool(cmd, "follow")
			ctx := cmd.Context()
			if follow {
				wt, err := waitTimeout(cmd)
				if err != nil {
					return err
				}
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, wt)
				defer cancel()
				if strings.HasSuffix(ref, "Build") {
					// Pin the alias so a new build cannot redirect later polls.
					resp, err := cl.do(ctx, "GET", path+"/"+ref+"/api/json?tree=number", nil)
					if err != nil {
						return err
					}
					raw, err := decodeBody(resp.body)
					if err != nil {
						return err
					}
					ref, err = buildRef(numStr(buildNumber(raw)))
					if err != nil {
						return output.NewError(output.CodeQueryError, "cannot resolve Jenkins build number", "")
					}
				}
			}
			text, size, more, err := fetchLog(ctx, cl, path, ref, 0)
			if err != nil {
				return err
			}

			jsonMode := cli.JSONMode(cmd)
			tail := defaultLogTail
			if cmd.Flags().Changed("limit") {
				tail = cli.FlagLimit(cmd)
			}
			truncated := false
			if !cli.FlagBool(cmd, "full") && tail > 0 && (!follow || !jsonMode) {
				text, truncated = tailLines(text, tail)
			}
			w := cmd.OutOrStdout()
			if !jsonMode {
				if truncated {
					if _, err := fmt.Fprintf(w, "... (showing last %d lines, --full for all)\n", tail); err != nil {
						return err
					}
				}
				if _, err := io.WriteString(w, text); err != nil {
					return err
				}
			}
			if follow && more {
				var whole strings.Builder
				if jsonMode {
					whole.WriteString(text)
					w = &whole
				}
				size, err = followLog(ctx, cl, path, ref, size, w)
				if jsonMode {
					text = whole.String()
				}
				if err != nil {
					if jsonMode {
						return cli.RenderPartial(cmd, logResult(args, text, size, true), meta(name, start, true), err)
					}
					return err
				}
			}
			if !jsonMode {
				return nil
			}
			return cli.RenderResult(cmd, logResult(args, text, size, truncated), meta(name, start, truncated))
		},
	}
	c.Flags().Bool("full", false, "print the whole log instead of the tail")
	c.Flags().Bool("follow", false, "stream new log chunks until the build's log is complete")
	addWaitTimeoutFlag(c)
	return c
}

// fetchLog reads the console log through logText/progressiveText starting
// at byte offset start. size is the total log size so far (X-Text-Size)
// and more reports whether the build is still producing output
// (X-More-Data) — the pair a --follow mode would poll with start=size.
func fetchLog(ctx context.Context, cl *client, path, ref string, startOffset int64) (text string, size int64, more bool, err error) {
	resp, err := cl.do(ctx, "GET",
		path+"/"+ref+"/logText/progressiveText?start="+strconv.FormatInt(startOffset, 10), nil)
	if err != nil {
		return "", 0, false, err
	}
	size = startOffset
	if s := resp.headers["X-Text-Size"]; s != "" || len(resp.body) > 0 {
		size, err = strconv.ParseInt(s, 10, 64)
		if err != nil || size < startOffset || (size == startOffset && len(resp.body) != 0) {
			return "", 0, false, output.NewError(output.CodeQueryError, "invalid Jenkins log offset", "check X-Text-Size or retry with a fixed build number")
		}
	}
	if flag := resp.headers["X-More-Data"]; flag != "" {
		more, err = strconv.ParseBool(flag)
		if err != nil {
			return "", 0, false, output.NewError(output.CodeQueryError, "invalid Jenkins X-More-Data header", "")
		}
	}
	return string(resp.body), size, more, nil
}

func followLog(ctx context.Context, cl *client, path, ref string, offset int64, w io.Writer) (int64, error) {
	for {
		if err := sleepCtx(ctx, logPollInterval); err != nil {
			return offset, waitCtxErr(ctx)
		}
		chunk, next, more, err := fetchLog(ctx, cl, path, ref, offset)
		if err != nil {
			if werr := waitCtxErr(ctx); werr != nil {
				return offset, werr
			}
			return offset, err
		}
		if _, err := io.WriteString(w, chunk); err != nil {
			return offset, err
		}
		offset = next
		if !more {
			return offset, nil
		}
	}
}

func logResult(args []string, log string, size int64, truncated bool) *output.Result {
	data := map[string]any{"job": args[0], "build": args[1], "size": size, "truncated": truncated, "log": log}
	if !utf8.ValidString(log) {
		data["log"] = base64.StdEncoding.EncodeToString([]byte(log))
		data["log_encoding"] = "base64"
	}
	return &output.Result{JSONData: data}
}

// tailLines counts a final terminator as part of the last line and keeps
// the original line endings, including consecutive empty lines.
func tailLines(s string, n int) (string, bool) {
	end := len(strings.TrimSuffix(s, "\n"))
	for i := 0; i < n; i++ {
		end = strings.LastIndexByte(s[:end], '\n')
		if end < 0 {
			return s, false
		}
	}
	return s[end+1:], true
}

func newBuildStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop <job> <n|alias>",
		Short: "Abort a running build (POST /job/.../{n}/stop)",
		Args:  cli.ExactArgs(2, "<job> <n|alias>", "job", "n|alias"),
		Example: `  muxcat jenkins build stop my-job 42
  muxcat jenkins build stop my-job last`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if conn.Readonly {
				return readonlyErr("build stop")
			}
			ref, err := buildRef(args[1])
			if err != nil {
				return err
			}
			// Jenkins answers with a 302 to the build page; the http client
			// follows it, so any non-2xx reaching here is a real failure.
			if _, err := cl.do(cmd.Context(), "POST", jobPath(args[0])+"/"+ref+"/stop", nil); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:   map[string]any{"job": args[0], "number": args[1], "stopped": true},
				Message: fmt.Sprintf("stop requested for %s #%s", args[0], args[1]),
			}, meta(name, start, false))
		},
	}
}
