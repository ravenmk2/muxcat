package jenkins

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// jobLsTree limits the job listing response to the fields the table needs;
// Jenkins answers api/json with every detail otherwise.
const jobLsTree = "jobs[name,fullName,url,color,buildable,lastBuild[number,result,timestamp,building]]"

// maxFolderDepth bounds folder recursion in job ls so pathological nesting
// (or a cyclic folder structure) cannot spin forever.
const maxFolderDepth = 10

func newJobCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "job",
		Short: "Inspect and operate Jenkins jobs",
		Long: `Inspect and operate Jenkins jobs: list jobs of the root or a
folder (folders are recursed into), show one job's details and build
parameter definitions, trigger a build (optionally waiting for the
result), or enable/disable a job. Jobs inside folders are addressed
by full name (folder/sub/job).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newJobLsCmd(),
		newJobShowCmd(),
		newJobBuildCmd(),
		newJobToggleCmd("enable", true),
		newJobToggleCmd("disable", false),
	)
	return c
}

func newJobLsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ls",
		Short: "List jobs, recursing into folders (GET /api/json)",
		Long: `List Jenkins jobs recursively to ten folder levels. JSON keeps
the entry response in jobs and adds listing with the same class filter
and row limit as the table. A depth or row cap sets meta.truncated.`,
		Args: cobra.NoArgs,
		Example: `  muxcat jenkins job ls
  muxcat jenkins job ls --folder team/backend
  muxcat jenkins job ls --class workflow-job
  muxcat jenkins job ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			list := jobListing{class: cli.FlagString(cmd, "class"), limit: cli.FlagLimit(cmd), jobs: []map[string]any{}}
			raw, err := list.fetch(cmd.Context(), cl, strings.Trim(cli.FlagString(cmd, "folder"), "/"), 0)
			if err != nil {
				return err
			}
			raw["listing"] = list.jobs
			rows := make([][]any, 0, len(list.jobs))
			for _, j := range list.jobs {
				rows = append(rows, []any{j["fullName"], simpleClass(str(j["_class"])), colorStatus(str(j["color"])), lastBuild(j["lastBuild"])})
			}
			return cli.RenderResult(cmd, &output.Result{
				Columns: []string{"full_name", "class", "status", "last_build"}, Rows: rows, JSONData: raw,
			}, meta(name, start, list.truncated))
		},
	}
	c.Flags().String("folder", "", "start the listing from this folder (full name, e.g. team/backend)")
	c.Flags().String("class", "", "show only jobs of this class (as shown in the class column, e.g. workflow-job, freestyle, folder)")
	return c
}

type jobListing struct {
	class     string
	limit     int
	jobs      []map[string]any
	truncated bool
}

// Keep the entry response for existing JSON consumers. Flatten descendants
// using their full name before applying the display limit and class filter.
func (list *jobListing) fetch(ctx context.Context, cl *client, folder string, depth int) (map[string]any, error) {
	prefix := ""
	if folder != "" {
		prefix = jobPath(folder)
	}
	resp, err := cl.do(ctx, "GET", prefix+"/api/json?tree="+jobLsTree, nil)
	if err != nil {
		return nil, err
	}
	raw, err := decodeBody(resp.body)
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	jobs, ok := m["jobs"].([]any)
	if !ok {
		return nil, output.NewError(output.CodeQueryError, "missing Jenkins jobs array", "check the folder or job type")
	}
	for _, item := range jobs {
		j, _ := item.(map[string]any)
		class := str(j["_class"])
		fullName := str(j["fullName"])
		if fullName == "" {
			fullName = str(j["name"])
			if fullName == "" {
				return nil, output.NewError(output.CodeQueryError, "Jenkins job has no name", "")
			}
			if folder != "" {
				fullName = folder + "/" + fullName
			}
			j = maps.Clone(j)
			j["fullName"] = fullName
		}
		if list.class == "" || strings.EqualFold(list.class, simpleClass(class)) {
			if list.limit > 0 && len(list.jobs) >= list.limit {
				list.truncated = true
				return m, nil
			}
			list.jobs = append(list.jobs, j)
		}
		if isFolder(class) {
			if depth >= maxFolderDepth {
				list.truncated = true
				continue
			}
			if _, err := list.fetch(ctx, cl, fullName, depth+1); err != nil {
				return nil, err
			}
			if list.truncated && list.limit > 0 && len(list.jobs) >= list.limit {
				return m, nil
			}
		}
	}
	return m, nil
}

// isFolder reports whether a job _class nests other jobs.
func isFolder(class string) bool {
	low := strings.ToLower(class)
	return strings.Contains(low, "folder") || strings.Contains(low, "multibranch")
}

// simpleClass shortens Jenkins' Java class names to a readable form.
func simpleClass(class string) string {
	low := strings.ToLower(class)
	switch {
	case strings.Contains(low, "multibranch"):
		return "multibranch"
	case strings.Contains(low, "folder"):
		return "folder"
	case strings.Contains(low, "workflowjob"):
		return "workflow-job"
	case strings.Contains(low, "freestyleproject"):
		return "freestyle"
	case strings.Contains(low, "matrixproject"):
		return "matrix"
	}
	if i := strings.LastIndex(class, "."); i >= 0 {
		return class[i+1:]
	}
	return class
}

// colorStatus maps a job color ball to a readable status. The _anime
// suffix marks a running build.
func colorStatus(color string) string {
	if strings.HasSuffix(color, "_anime") {
		return "building"
	}
	switch color {
	case "blue":
		return "success"
	case "red":
		return "failed"
	case "yellow":
		return "unstable"
	case "aborted", "disabled":
		return color
	case "notbuilt":
		return "not_built"
	}
	return color
}

// lastBuild renders the lastBuild object as "#N RESULT".
func lastBuild(v any) string {
	b, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	num := numStr(b["number"])
	if num == "" {
		return ""
	}
	res := str(b["result"])
	if building, known := b["building"].(bool); building || (!known && res == "") {
		res = "BUILDING"
	} else if res == "" {
		return "#" + num
	}
	return "#" + num + " " + res
}

func newJobShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <job>",
		Short: "Show job details and parameter definitions with sensitive defaults masked",
		Args:  cli.ExactArgs(1, "<job>", "job"),
		Example: `  muxcat jenkins job show my-job
  muxcat jenkins job show team/backend/deploy --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, _, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			job := args[0]
			resp, err := cl.do(cmd.Context(), "GET", jobPath(job)+"/api/json?tree="+jobShowTree, nil)
			if err != nil {
				return err
			}
			raw, err := decodeBody(resp.body)
			if err != nil {
				return err
			}
			m, _ := raw.(map[string]any)
			value := map[string]any{
				"name":                  str(m["displayName"]),
				"full_name":             str(m["fullName"]),
				"description":           str(m["description"]),
				"url":                   str(m["url"]),
				"buildable":             m["buildable"],
				"status":                colorStatus(str(m["color"])),
				"concurrent_build":      m["concurrentBuild"],
				"health":                healthReport(m["healthReport"]),
				"last_build":            lastBuild(m["lastBuild"]),
				"last_successful_build": buildNumber(m["lastSuccessfulBuild"]),
				"last_failed_build":     buildNumber(m["lastFailedBuild"]),
				"parameters":            paramDefs(m["property"]),
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:    textValue(value),
				JSONData: value,
				Syntax:   "yaml",
			}, meta(name, start, false))
		},
	}
}

// jobShowTree fetches the job detail plus its parameter definitions.
const jobShowTree = "displayName,fullName,description,url,buildable,color,concurrentBuild," +
	"healthReport[description,score],lastBuild[number,result,timestamp,building]," +
	"lastSuccessfulBuild[number],lastFailedBuild[number]," +
	"property[parameterDefinitions[name,type,_class,defaultParameterValue[value],description]]"

func newJobBuildCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "build <job>",
		Short: "Trigger a build of a job (POST /job/.../build[WithParameters])",
		Long:  "Trigger a build with optional parameters. With --wait, validate the positive --wait-timeout before submitting the build, then poll for its result.",
		Args:  cli.ExactArgs(1, "<job>", "job"),
		Example: `  muxcat jenkins job build my-job
  muxcat jenkins job build my-job --param ENV=uat --param TAG=v1.2.3
  muxcat jenkins job build my-job --wait
  muxcat jenkins job build team/backend/deploy --wait --wait-timeout 30m`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if conn.Readonly {
				return readonlyErr("job build")
			}
			wait := cli.FlagBool(cmd, "wait")
			var wt time.Duration
			if wait {
				wt, err = waitTimeout(cmd)
				if err != nil {
					return err
				}
			}
			rawParams, _ := cmd.Flags().GetStringArray("param")
			params, err := parseParams(rawParams)
			if err != nil {
				return err
			}
			job := args[0]
			path := jobPath(job)
			// Parameterized jobs reject a bare POST /build (400 "Nothing
			// is submitted": Stapler expects a form), while
			// buildWithParameters triggers them fine even with an empty
			// query (defaults apply). Probe the job's property list to
			// pick the endpoint instead of matching on error text; a
			// probe failure (e.g. 404, job does not exist) surfaces as-is.
			parameterized, err := jobParameterized(cmd.Context(), cl, path)
			if err != nil {
				return err
			}
			endpoint := path + "/build"
			if parameterized || len(params) > 0 {
				// --param on a non-parameterized job still goes to
				// buildWithParameters so Jenkins can validate the input.
				endpoint = path + "/buildWithParameters"
				if len(params) > 0 {
					endpoint += "?" + params.Encode()
				}
			}
			// A rejected build may echo parameters in a URL or error page.
			for key, values := range params {
				if sensitiveParamRe.MatchString(key) {
					cl.sensitiveParams = append(cl.sensitiveParams, values...)
				}
			}
			// A nil body still rides send(), so the crumb is attached.
			resp, err := cl.do(cmd.Context(), "POST", endpoint, nil)
			if err != nil {
				return err
			}
			id, err := queueID(resp.headers["Location"])
			if err != nil {
				return err
			}
			if !wait {
				return cli.RenderResult(cmd, &output.Result{
					Value: map[string]any{
						"queued":    true,
						"queue_id":  id,
						"queue_url": resp.headers["Location"],
					},
					Message: fmt.Sprintf("queued build for %s (queue item %s)", job, id),
				}, meta(name, start, false))
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), wt)
			defer cancel()
			number, err := waitQueue(ctx, cl, path, id)
			if err != nil {
				return err
			}
			summary, err := waitBuild(ctx, cl, path, number)
			if err != nil {
				return err
			}
			value := map[string]any{
				"job":       job,
				"number":    summary["number"],
				"result":    summary["result"],
				"duration":  formatDuration(summary["duration"]),
				"url":       summary["url"],
				"timestamp": formatTS(summary["timestamp"]),
			}
			res := &output.Result{Value: textValue(value), JSONData: value, Syntax: "yaml"}
			// SUCCESS/UNSTABLE exit 0; FAILURE/ABORTED (and anything else)
			// report the summary but fail with QUERY_ERROR (exit 5).
			if result := str(summary["result"]); result == "SUCCESS" || result == "UNSTABLE" {
				return cli.RenderResult(cmd, res, meta(name, start, false))
			}
			return cli.RenderPartial(cmd, res, meta(name, start, false),
				output.NewError(output.CodeQueryError,
					fmt.Sprintf("build #%d finished with %s", number, str(summary["result"])),
					fmt.Sprintf("inspect the log with muxcat jenkins build log %s %d", job, number)))
		},
	}
	c.Flags().StringArray("param", nil, "build parameter as k=v (repeatable); switches to buildWithParameters")
	c.Flags().Bool("wait", false, "wait for the build to finish and report its result")
	addWaitTimeoutFlag(c)
	return c
}

// newJobToggleCmd builds the enable/disable pair; enabled selects which.
func newJobToggleCmd(verb string, enabled bool) *cobra.Command {
	return &cobra.Command{
		Use:   verb + " <job>",
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " a job (POST /job/.../" + verb + ")",
		Args:  cli.ExactArgs(1, "<job>", "job"),
		Example: fmt.Sprintf(`  muxcat jenkins job %s my-job
  muxcat jenkins job %s team/backend/deploy`, verb, verb),
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, _, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if conn.Readonly {
				return readonlyErr("job " + verb)
			}
			// Jenkins answers with a 302 to the job page; the http client
			// follows it, so any non-2xx reaching here is a real failure.
			if _, err := cl.do(cmd.Context(), "POST", jobPath(args[0])+"/"+verb, nil); err != nil {
				return err
			}
			return cli.RenderResult(cmd, &output.Result{
				Value:   map[string]any{"job": args[0], "enabled": enabled},
				Message: fmt.Sprintf("%sd job %s", verb, args[0]),
			}, meta(name, start, false))
		},
	}
}

// readonlyErr rejects a write command on a readonly connection.
func readonlyErr(what string) *output.Error {
	return output.NewError(output.CodeReadonlyViolation,
		what+" is not allowed on a readonly connection",
		"use a writable connection (-c), or recreate the connection without --readonly")
}

// jobParameterized probes whether a job declares build parameters
// (multibranch branch jobs can be parameterized too; the same shape
// applies).
func jobParameterized(ctx context.Context, cl *client, path string) (bool, error) {
	resp, err := cl.do(ctx, "GET", path+"/api/json?tree=property[parameterDefinitions[name]]", nil)
	if err != nil {
		return false, err
	}
	raw, err := decodeBody(resp.body)
	if err != nil {
		return false, err
	}
	m, _ := raw.(map[string]any)
	props, _ := m["property"].([]any)
	for _, item := range props {
		if p, ok := item.(map[string]any); ok {
			if defs, ok := p["parameterDefinitions"].([]any); ok && len(defs) > 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

// healthReport renders the health report as "description (score%)" entries.
func healthReport(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, fmt.Sprintf("%s (%v%%)", str(m["description"]), m["score"]))
	}
	return out
}

// buildNumber extracts the number of a build reference object.
func buildNumber(v any) any {
	if b, ok := v.(map[string]any); ok {
		if n, ok := b["number"]; ok {
			return n
		}
	}
	return nil
}

// paramDefs flattens the job property list into parameter definitions.
// Password-type default values are credentials and masked as *** (an
// empty value stays empty so it remains possible to tell whether a
// default is set).
func paramDefs(v any) []map[string]any {
	props, _ := v.([]any)
	var out []map[string]any
	for _, item := range props {
		p, ok := item.(map[string]any)
		if !ok {
			continue
		}
		defs, _ := p["parameterDefinitions"].([]any)
		for _, d := range defs {
			def, ok := d.(map[string]any)
			if !ok {
				continue
			}
			ptype := str(def["type"])
			dv := ""
			if dpv, ok := def["defaultParameterValue"].(map[string]any); ok {
				dv = valueString(dpv["value"])
			}
			if dv != "" && (sensitiveParamRe.MatchString(str(def["name"])) || sensitiveParamRe.MatchString(ptype) || sensitiveParamRe.MatchString(str(def["_class"]))) {
				dv = "***"
			}
			out = append(out, map[string]any{
				"name":        str(def["name"]),
				"type":        ptype,
				"default":     dv,
				"description": str(def["description"]),
			})
		}
	}
	return out
}

// str reads a decoded JSON string field.
func str(v any) string {
	s, _ := v.(string)
	return s
}

// numStr reads a decoded JSON number field as an integer string.
func numStr(v any) string {
	if f, ok := jsonutil.Int64(v); ok {
		return fmt.Sprintf("%d", f)
	}
	return ""
}

// valueString renders a parameter value (string, bool, number) as text.
func valueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case map[string]any, []any:
		raw, _ := json.Marshal(t)
		return string(raw)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// textValue flattens nested structures of a Value map into compact JSON
// strings so text modes stay readable (fmt's %v on maps is not).
func textValue(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch v.(type) {
		case map[string]any, []any, []map[string]any, []string:
			if b, err := json.Marshal(v); err == nil {
				out[k] = string(b)
			} else {
				out[k] = fmt.Sprint(v)
			}
		default:
			out[k] = v
		}
	}
	return out
}

// formatTS renders a Jenkins millisecond epoch as local readable time.
func formatTS(v any) string {
	f, ok := jsonutil.Int64(v)
	if !ok {
		return ""
	}
	return time.UnixMilli(f).Local().Format("2006-01-02 15:04:05.000 -07:00")
}

// formatDuration humanizes a Jenkins millisecond duration.
func formatDuration(v any) string {
	f, ok := jsonutil.Int64(v)
	if !ok {
		return ""
	}
	if f > math.MaxInt64/int64(time.Millisecond) || f < math.MinInt64/int64(time.Millisecond) {
		return fmt.Sprintf("%dms", f)
	}
	return (time.Duration(f) * time.Millisecond).String()
}
