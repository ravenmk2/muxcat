package cli

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/connector"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
)

// connectionSummary is an allowlist. Never render raw configuration maps.
type connectionSummary struct {
	connector, name, instance string
	readonly, isDefault       bool
}

func listConnections() ([]connectionSummary, error) {
	var items []connectionSummary
	var failures []string
	for _, kind := range connector.Names() {
		doc, err := config.Inspect(kind + ".json")
		if err != nil {
			failures = append(failures, kind)
			continue
		}
		conns, _ := doc["connections"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(conns)) {
			c, _ := conns[name].(map[string]any)
			instance, _ := c["instance"].(string)
			ro, _ := c["readonly"].(bool)
			items = append(items, connectionSummary{kind, name, instance, ro, doc["defaultConnection"] == name})
		}
	}
	if len(failures) > 0 {
		return items, output.NewError(output.CodeConfigInvalid, "invalid connector configuration: "+strings.Join(failures, ", "), "run muxcat config validate")
	}
	return items, nil
}

func newConnCmd() *cobra.Command {
	group := &cobra.Command{Use: "conn", Short: "List and test connections across connectors",
		Long: `List locally configured connections with muxcat conn ls.
Test them with muxcat conn test or muxcat conn test --connector redis.
Use muxcat <connector> conn for changes or endpoint details.`}
	group.AddCommand(newConnTestCmd())
	group.AddCommand(&cobra.Command{
		Use: "ls", Short: "List connection names, instance references and policies across connectors",
		Args: cobra.NoArgs, Example: `  muxcat conn ls
  muxcat conn ls --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			items, err := listConnections()
			res := &output.Result{Columns: []string{"connector", "name", "instance", "readonly", "default"}}
			for _, item := range items {
				res.Rows = append(res.Rows, []any{item.connector, item.name, item.instance, item.readonly, item.isDefault})
			}
			var meta output.Meta
			res.Rows, meta.Truncated = output.ApplyLimit(res.Rows, FlagLimit(cmd))
			meta.ElapsedMS = time.Since(start).Milliseconds()
			if err != nil {
				return RenderPartial(cmd, res, meta, err)
			}
			return RenderResult(cmd, res, meta)
		},
	})
	return group
}

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use: "doctor", Short: "Check configuration, references and stored credentials offline",
		Long: `Check local documents, default connections, instance references and
credential decryption. No network connections are made. An unconfigured
master key is optional when no credentials are stored.`,
		Args: cobra.NoArgs, Example: `  muxcat doctor
  muxcat doctor --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			res := &output.Result{Columns: []string{"check", "status", "detail"}}
			key, source, keyErr := secret.MasterKey()
			defer clear(key)
			var issue error
			record := func(name string, err error) {
				status, detail := "ok", ""
				if err != nil {
					if issue == nil {
						issue = err
					}
					status = output.ToError(err).Code
					detail = output.ToError(err).Message
				}
				res.Rows = append(res.Rows, []any{name, status, detail})
			}
			if source == secret.SourceNone && keyErr != nil && output.ToError(keyErr).Code == output.CodeKeyUnavailable {
				res.Rows = append(res.Rows, []any{"master key", "not configured", ""})
			} else {
				record("master key", keyErr)
			}
			for _, file := range connectorNamesConfigFiles() {
				doc, err := config.Inspect(file)
				if err != nil {
					record(file, err)
					continue
				}
				if doc == nil {
					continue
				}
				if err = checkReferences(doc); err == nil {
					err = secret.Credentials(file, doc, func(_ map[string]any, _ string, blob string) error {
						if keyErr != nil {
							return keyErr
						}
						plain, err := secret.Decrypt(key, blob)
						clear(plain)
						return err
					})
				}
				record(file, err)
			}
			meta := output.Meta{ElapsedMS: time.Since(start).Milliseconds()}
			if issue != nil {
				return RenderPartial(cmd, res, meta, output.NewError(output.ToError(issue).Code, "one or more local checks failed", "check muxcat config validate, config key status and connection references"))
			}
			return RenderResult(cmd, res, meta)
		},
	}
}

func checkReferences(doc config.Doc) error {
	inst, _ := doc["instances"].(map[string]any)
	conns, _ := doc["connections"].(map[string]any)
	if name, _ := doc["defaultConnection"].(string); name != "" && conns[name] == nil {
		return output.NewError(output.CodeConfigInvalid, "default connection is missing", "")
	}
	for _, raw := range conns {
		conn, _ := raw.(map[string]any)
		name, _ := conn["instance"].(string)
		if inst[name] == nil {
			return output.NewError(output.CodeConfigInvalid, "referenced instance is missing", "")
		}
	}
	return nil
}

type commandInfo struct {
	Path    string     `json:"path"`
	Usage   string     `json:"usage"`
	Summary string     `json:"summary"`
	Flags   []flagInfo `json:"flags"`
}
type flagInfo struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Usage string `json:"usage"`
}

// describe reads static help only. Runtime flag values can contain secrets.
func describe(root *cobra.Command, kind string) []commandInfo {
	var commands []commandInfo
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" {
			return
		}
		if c.HasAvailableSubCommands() {
			for _, child := range c.Commands() {
				walk(child)
			}
			return
		}
		if !c.Runnable() {
			return
		}
		info := commandInfo{Path: c.CommandPath(), Usage: c.Use, Summary: c.Short, Flags: []flagInfo{}}
		for _, set := range []*pflag.FlagSet{c.LocalFlags(), c.InheritedFlags()} {
			set.VisitAll(func(f *pflag.Flag) {
				if !f.Hidden {
					info.Flags = append(info.Flags, flagInfo{f.Name, f.Value.Type(), f.Usage})
				}
			})
		}
		commands = append(commands, info)
	}
	for _, c := range root.Commands() {
		if c.Name() == kind {
			walk(c)
			break
		}
	}
	return commands
}

func newDescribeCmd() *cobra.Command {
	return &cobra.Command{
		Use: "describe <connector>", Short: "List commands and include flag metadata in JSON",
		Args: ExactArgs(1, "<connector>", "connector"), Example: `  muxcat connector describe redis
  muxcat connector describe mysql --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := args[0]
			if !slices.Contains(connector.Names(), kind) {
				return output.NewError(output.CodeConnectorUnknown, "unknown connector", "run muxcat connector ls")
			}
			infos := describe(cmd.Root(), kind)
			result := &output.Result{Columns: []string{"command", "summary"}, JSONData: map[string]any{"connector": kind, "commands": infos}}
			for _, info := range infos {
				result.Rows = append(result.Rows, []any{info.Path, info.Summary})
			}
			return RenderResult(cmd, result, output.Meta{Connector: kind})
		},
	}
}
