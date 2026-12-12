package cli

import (
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/secret"
)

func newConfigCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "config",
		Short: "Manage configuration",
		Long: `Manage muxcat's own configuration: global defaults in config.json
(get/set by dot path), the master key that encrypts stored credentials
(key), config file validation, and the config directory location
(path). Files live under MUXCAT_HOME (see: muxcat config path).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newConfigPathCmd(),
		newConfigGetCmd(),
		newConfigSetCmd(),
		newConfigKeyCmd(),
		newConfigValidateCmd(),
	)
	return c
}

func newConfigPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "path",
		Short:   "Print the config directory path",
		Args:    cobra.NoArgs,
		Example: `  muxcat config path`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := config.Dir()
			if err != nil {
				return err
			}
			return RenderResult(cmd, &output.Result{Message: dir}, output.Meta{})
		},
	}
}

func newConfigGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <key>",
		Short: "Read a config value by dot path (config.json paths are implicitly prefixed with props.)",
		Args:  ExactArgs(1, "<key>", "key"),
		Example: `  muxcat config get defaults.output
  muxcat config get defaults.timeout --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			doc, err := config.LoadMain()
			if err != nil {
				return err
			}
			path := config.NormalizePath(config.MainFile, args[0])
			v, ok := config.Get(doc, path)
			if !ok {
				return output.NewError(output.CodeConfigInvalid,
					"config key not found: "+path, "set it with muxcat config set "+args[0]+" <value>")
			}
			return RenderResult(cmd, &output.Result{Value: v}, output.Meta{})
		},
	}
}

func newConfigSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Validate and write a config value by dot path",
		Long:  "Values are parsed as JSON, falling back to text. To manage the master key source, use muxcat config key init or unset-source.",
		Args:  ExactArgs(2, "<key> <value>", "key", "value"),
		Example: `  muxcat config set defaults.output json
  muxcat config set defaults.limit 500`,
		RunE: func(cmd *cobra.Command, args []string) error {
			path := config.NormalizePath(config.MainFile, args[0])
			if err := config.SetMain(path, args[1]); err != nil {
				return err
			}
			// A change to defaults.output applies to this command's reply as well.
			RuntimeFrom(cmd.Context()).defaults = nil
			return RenderResult(cmd, &output.Result{Message: "set " + path}, output.Meta{})
		},
	}
}

func newConfigKeyCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "key",
		Short: "Manage the master key",
		Long: `Select the master key that encrypts stored credentials.
Run muxcat config key init to set up the platform default, then
muxcat config key status to inspect the selection. With no selection,
automation can supply a Base64-encoded 32-byte key through MUXCAT_KEY.
To re-encrypt into a new directory, use muxcat config key rotate --out <dir>.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newConfigKeyInitCmd(), newConfigKeyStatusCmd(), newConfigKeyUnsetSourceCmd(), newConfigKeyRotateCmd())
	return c
}

func newConfigKeyInitCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "init",
		Short: "Select and initialize the master key source",
		Long: `Reuse the configured source, or select file on Linux and keyring on
Windows and macOS for the first initialization. File and keyring reuse
an existing key or create one on first selection. Env validates MUXCAT_KEY
and stores only the source name. Existing credentials require the same key.`,
		Args: cobra.NoArgs,
		Example: `  muxcat config key init
  muxcat config key init --source=file
  muxcat config key init --source=keyring
  muxcat config key init --source=env`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			source := secret.Source(FlagString(cmd, "source"))
			if cmd.Flags().Changed("source") && source == secret.SourceNone {
				return output.NewError(output.CodeConfigInvalid, "--source requires a value", "choose file, keyring or env")
			}
			selected, err := secret.InitKey(source)
			if err != nil {
				return err
			}
			return RenderResult(cmd, &output.Result{Message: "master key source: " + string(selected)}, output.Meta{})
		},
	}
	c.Flags().String("source", "", "master key source (file, keyring or env)")
	return c
}

func newConfigKeyUnsetSourceCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset-source",
		Short: "Clear the master key source selection",
		Long: `Clear the selection and keep the stored master key and encrypted
credentials. MUXCAT_KEY can then supply the key directly. To keep reading
existing credentials, use the same 32 key bytes in the next source.`,
		Args:    cobra.NoArgs,
		Example: `  muxcat config key unset-source`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := secret.UnsetSource(); err != nil {
				return err
			}
			return RenderResult(cmd, &output.Result{Message: "master key source unset"}, output.Meta{})
		},
	}
}

func newConfigKeyStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Report the master key's source and availability",
		Long: `Show the effective source and the checks performed on that backend.
Initialized means a source was explicitly selected. It is false when
MUXCAT_KEY supplies a key without prior initialization.`,
		Args: cobra.NoArgs,
		Example: `  muxcat config key status
  muxcat config key status --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fields, err := secret.Probe()
			result := &output.Result{Value: fields}
			if err != nil {
				if len(fields) == 0 {
					return err
				}
				return RenderPartial(cmd, result, output.Meta{}, err)
			}
			return RenderResult(cmd, result, output.Meta{})
		},
	}
}

func newConfigKeyRotateCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "rotate --out <new-directory>",
		Short: "Export connections under a new file-backed master key",
		Long: `Verify and re-encrypt stored credentials in a new configuration directory.
The parent directory must exist. Only config.json and registered connector
documents are copied. Keep the original key source for rollback.
Set MUXCAT_HOME to the new directory to activate it after a successful export.`,
		Args: cobra.NoArgs,
		Example: `  muxcat config key rotate --out ./muxcat-new
  muxcat config key rotate --out ./muxcat-new --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dest := FlagString(cmd, "out")
			if dest == "" {
				return output.NewError(output.CodeMissingArgument, "missing --out", "choose a new directory")
			}
			count, err := secret.Rotate(dest, connectorNamesConfigFiles())
			if err != nil {
				return err
			}
			return RenderResult(cmd, &output.Result{Value: map[string]any{"credentials": count, "source": "file", "activated": false}, Message: "Export verified. Set MUXCAT_HOME to the new directory to activate it."}, output.Meta{})
		},
	}
	c.Flags().String("out", "", "new directory for the rotated configuration")
	return c
}
