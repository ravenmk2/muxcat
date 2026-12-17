package cli

import (
	"math"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/jsonutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// Built-in defaults, used when neither the flag nor props.defaults
// specifies a value.
const (
	DefaultTimeout = 30 * time.Second
	DefaultLimit   = 1000
)

// FlagString reads a string flag, returning "" when undefined.
func FlagString(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}

// FlagBool reads a bool flag, returning false when undefined.
func FlagBool(cmd *cobra.Command, name string) bool {
	v, _ := cmd.Flags().GetBool(name)
	return v
}

// defaults holds the props.defaults values from config.json.
type defaults struct {
	output   string
	color    string
	timeout  string
	limit    int
	hasLimit bool
}

// loadDefaults reads props.defaults from config.json. Missing or broken
// config yields zero values and never blocks the command.
func loadDefaults() defaults {
	doc, err := config.LoadMain()
	if err != nil {
		return defaults{}
	}
	d, _ := config.Get(doc, "props.defaults")
	m, _ := d.(map[string]any)
	var out defaults
	out.output, _ = m["output"].(string)
	out.color, _ = m["color"].(string)
	out.timeout, _ = m["timeout"].(string)
	if limit, ok := jsonutil.Int64(m["limit"]); ok && limit >= 0 && limit <= math.MaxInt {
		out.limit, out.hasLimit = int(limit), true
	}
	return out
}

func commandDefaults(cmd *cobra.Command) defaults {
	if d := RuntimeFrom(cmd.Context()).defaults; d != nil {
		return *d
	}
	return loadDefaults()
}

func resolveMode(cmd *cobra.Command, d defaults) (output.Mode, error) {
	flags := cmd.Flags()
	if flags.Lookup("json") == nil {
		flags = cmd.Root().PersistentFlags()
	}
	format, _ := flags.GetString("output")
	if flags.Changed("output") {
		d.output = ""
	}
	jsonOut, _ := flags.GetBool("json")
	return output.ResolveMode(format, jsonOut, d.output, RuntimeFrom(cmd.Context()).TTY)
}

// JSONMode includes the configured default for commands with streaming paths.
func JSONMode(cmd *cobra.Command) bool {
	mode, _ := resolveMode(cmd, commandDefaults(cmd))
	return mode == output.ModeJSON
}

// FlagTimeout resolves the command timeout: an explicit --timeout flag >
// props.defaults.timeout > DefaultTimeout.
func FlagTimeout(cmd *cobra.Command) time.Duration {
	if cmd.Flags().Changed("timeout") {
		if d, err := cmd.Flags().GetDuration("timeout"); err == nil {
			return d
		}
	}
	if s := commandDefaults(cmd).timeout; s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return DefaultTimeout
}

// FlagLimit resolves the query row limit: an explicit --limit flag >
// props.defaults.limit > DefaultLimit. 0 disables truncation.
func FlagLimit(cmd *cobra.Command) int {
	if cmd.Flags().Changed("limit") {
		if n, err := cmd.Flags().GetInt("limit"); err == nil {
			return n
		}
	}
	if d := commandDefaults(cmd); d.hasLimit {
		return d.limit
	}
	return DefaultLimit
}

// resolveRenderer resolves the output mode by flag > configured default >
// auto and constructs the Renderer.
func resolveRenderer(cmd *cobra.Command) (output.Renderer, output.Mode, error) {
	rt := RuntimeFrom(cmd.Context())
	defs := commandDefaults(cmd)
	mode, err := resolveMode(cmd, defs)
	if err != nil {
		return nil, "", err
	}
	color := output.ResolveColor(defs.color, FlagBool(cmd, "no-color"), rt.TTY)
	return output.NewRenderer(mode, color), mode, nil
}

// RenderResult renders a command result uniformly: json mode wraps it in
// an envelope, other modes use the corresponding Renderer.
func RenderResult(cmd *cobra.Command, r *output.Result, meta output.Meta) error {
	renderer, mode, err := resolveRenderer(cmd)
	if err != nil {
		return err
	}
	if mode == output.ModeJSON {
		return output.WriteEnvelope(cmd.OutOrStdout(), output.Success(r.Payload(), meta))
	}
	return renderer.Render(cmd.OutOrStdout(), r)
}

// RenderPartial renders a partial result followed by an error: text modes
// render r normally and return err (the error text goes to stderr at exit);
// json mode skips rendering and attaches r.Payload() to the error so the
// failure envelope still carries the partial data.
func RenderPartial(cmd *cobra.Command, r *output.Result, meta output.Meta, err error) error {
	renderer, mode, rerr := resolveRenderer(cmd)
	if rerr != nil {
		return rerr
	}
	if mode == output.ModeJSON {
		e := *output.ToError(err)
		e.Meta = meta
		return e.WithData(r.Payload())
	}
	if rerr := renderer.Render(cmd.OutOrStdout(), r); rerr != nil {
		return rerr
	}
	return err
}
