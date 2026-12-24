package openobserve

import (
	"encoding/json"
	"io"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

const lastUsage = "relative window of at least 1us, e.g. 45m, 2h, 1h30m or 3d (whole days only for d). Mutually exclusive with --start-time/--end-time"

func newQueryCmd() *cobra.Command {
	c := &cobra.Command{
		Use:     "query [<sql>]",
		Aliases: []string{"search"},
		Short:   "Query logs with SQL (POST /api/{org}/_search)",
		Long: `Query logs with SQL (POST /api/{org}/_search). The SQL comes
from the positional argument or --sql-file <path> (- reads stdin);
the two are mutually exclusive. Use muxcat o2 fields <stream> to
check field names and types before writing SQL.

The time window defaults to the last hour: --last picks a relative
window, or give --start-time/--end-time as unix microseconds,
RFC3339, a negative duration like -1h, or now. --from/--size page
the hits.

Text modes retain simple SELECT fields and AS aliases, including missing
columns (NULL). _timestamp comes first. It and recognizable MIN/MAX of
_timestamp show local time with microseconds and a UTC offset.
--json carries the full response. --limit caps text rows only.
Partial responses set meta.truncated or warn on stderr in text mode.

A disconnect before any response bytes triggers one retry within the
original timeout. Errors report the connection, absolute time window,
elapsed time, retry count and available trace/request IDs. A successful
retry reports these details on stderr.`,
		Args: cobra.MaximumNArgs(1),
		Example: `  muxcat openobserve query "SELECT * FROM app_logs" --last 2h
  muxcat openobserve query "SELECT level, count(*) FROM app_logs GROUP BY level" --start-time -6h
  muxcat openobserve query --sql-file report.sql --json
  echo "SELECT * FROM app_logs" | muxcat o2 query --sql-file -`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			sql, err := resolveSQL(cmd, args)
			if err != nil {
				return err
			}
			from, _ := cmd.Flags().GetInt("from")
			size, _ := cmd.Flags().GetInt("size")
			if from < 0 || size < 0 {
				return output.NewError(output.CodeConfigInvalid,
					"--from and --size must be >= 0", "")
			}
			now := time.Now()
			startT, endT, err := resolveTimeWindow(cmd, now)
			if err != nil {
				return err
			}

			name, conn, cl, timeout, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			reqBody, err := json.Marshal(map[string]any{
				"query": map[string]any{
					"sql":        sql,
					"start_time": startT.UnixMicro(),
					"end_time":   endT.UnixMicro(),
					"from":       from,
					"size":       size,
				},
				// The effective command timeout doubles as the API's own
				// timeout field (seconds).
				"timeout": 1 + (timeout-1)/time.Second,
			})
			if err != nil {
				return err
			}
			resp, err := cl.search(cmd, "/api/"+url.PathEscape(conn.org())+"/_search", reqBody, startT, endT)
			if err != nil {
				return err
			}
			return resp.render(cmd, name, start, sql)
		},
	}
	c.Flags().String("sql-file", "", "read the SQL from a file (- reads stdin); mutually exclusive with the sql argument")
	c.Flags().String("start-time", "", "query start time: unix microseconds, RFC3339, or a negative duration like -1h")
	c.Flags().String("end-time", "", "query end time: unix microseconds, RFC3339, a negative duration, or now")
	c.Flags().String("last", "", lastUsage)
	c.Flags().Int("from", 0, "offset of the first hit (maps to the API's from field)")
	c.Flags().Int("size", 100, "maximum number of hits (maps to the API's size field)")
	c.AddCommand(newQueryAroundCmd(), newQueryValuesCmd())
	return c
}

// resolveSQL reads the SQL from the positional argument or --sql-file;
// the two are mutually exclusive and one of them is required.
func resolveSQL(cmd *cobra.Command, args []string) (string, error) {
	file := cli.FlagString(cmd, "sql-file")
	switch {
	case len(args) == 1 && file != "":
		return "", output.NewError(output.CodeMissingArgument,
			"sql argument and --sql-file are mutually exclusive", "")
	case file == "-":
		if cli.StdinIsTerminal(cmd) {
			return "", output.NewError(output.CodeMissingArgument,
				"--sql-file - reads the SQL from stdin, but stdin is a terminal",
				"pipe the SQL in, or pass a file path")
		}
		raw, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return "", output.NewError(output.CodeGeneral,
				"cannot read SQL from stdin: "+err.Error(), "")
		}
		return string(raw), nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", output.NewError(output.CodeGeneral,
				"cannot read SQL file "+file+": "+err.Error(), "")
		}
		return string(raw), nil
	case len(args) == 1:
		return args[0], nil
	default:
		return "", output.NewError(output.CodeMissingArgument,
			"missing sql (usage: "+cmd.CommandPath()+" <sql> or --sql-file <path>)", "")
	}
}

// resolveTimeWindow computes the query's [start, end) window from --last or
// --start-time/--end-time, defaulting to the last hour.
func resolveTimeWindow(cmd *cobra.Command, now time.Time) (time.Time, time.Time, error) {
	end := now
	startT := now.Add(-time.Hour)
	if cmd.Flags().Changed("last") {
		if cmd.Flags().Changed("start-time") || cmd.Flags().Changed("end-time") {
			return time.Time{}, time.Time{}, output.NewError(output.CodeMissingArgument,
				"--last and --start-time/--end-time are mutually exclusive", "")
		}
		d, err := parseLast(cli.FlagString(cmd, "last"))
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		return now.Add(-d), end, nil
	}
	if s := cli.FlagString(cmd, "start-time"); s != "" {
		t, err := parseTime(s, now)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		startT = t
	}
	if s := cli.FlagString(cmd, "end-time"); s != "" {
		t, err := parseTime(s, now)
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		end = t
	}
	if startT.UnixMicro() >= end.UnixMicro() {
		return time.Time{}, time.Time{}, output.NewError(output.CodeConfigInvalid,
			"start-time must be before end-time at microsecond precision", "")
	}
	return startT, end, nil
}

func parseLast(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		const day = 24 * time.Hour
		n, err := strconv.ParseInt(days, 10, 64)
		if err == nil && n > 0 && n <= math.MaxInt64/int64(day) {
			return time.Duration(n) * day, nil
		}
	} else if d, err := time.ParseDuration(s); err == nil && d >= time.Microsecond {
		return d, nil
	}
	return 0, output.NewError(output.CodeConfigInvalid, "invalid --last value", lastUsage)
}

// parseTime parses a --start-time/--end-time value: unix microseconds (all
// digits), RFC3339, a negative Go duration relative to now (e.g. -1h), or
// the literal "now".
func parseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "now") {
		return now, nil
	}
	if isAllDigits(s) {
		us, err := strconv.ParseInt(s, 10, 64)
		if err == nil {
			return time.UnixMicro(us), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d < 0 {
		return now.Add(d), nil
	}
	return time.Time{}, output.NewError(output.CodeConfigInvalid,
		"invalid time value: "+s,
		"examples: 1719900000000000 (µs), 2026-07-03T12:00:00Z (RFC3339), -1h (relative), now")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
