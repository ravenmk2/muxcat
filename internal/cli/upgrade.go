package cli

import (
	"context"
	"fmt"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/output"
	"github.com/ravenmk2/muxcat/internal/upgrade"
)

// upgradeTheme holds the lipgloss styles for the upgrade command's TTY
// output, reusing the help template's palette. With color off every style
// is the identity.
type upgradeTheme struct {
	header  lipgloss.Style // purple: command hints
	version lipgloss.Style // blue: version numbers
	path    lipgloss.Style // blue: asset names and file paths
	success lipgloss.Style // green: success lines
}

func newUpgradeTheme(color bool) upgradeTheme {
	style := func(hex string) lipgloss.Style {
		s := lipgloss.NewStyle()
		if color {
			return s.Foreground(lipgloss.Color(hex))
		}
		return s
	}
	return upgradeTheme{
		header:  style("#7D56F4"),
		version: style("#2D9CDB"),
		path:    style("#2D9CDB"),
		success: style("#04B575"),
	}
}

// upgradeDefaultTimeout bounds the whole upgrade command (release lookup,
// downloads and retries). Much longer than the query-oriented global
// default of 30s, since release assets are tens of MB. An explicit
// --timeout flag always wins.
const upgradeDefaultTimeout = 5 * time.Minute

// upgradeTimeout resolves the command timeout: an explicit --timeout flag,
// otherwise upgradeDefaultTimeout (props.defaults.timeout is query-oriented
// and ignored here).
func upgradeTimeout(cmd *cobra.Command) time.Duration {
	if cmd.Flags().Changed("timeout") {
		return FlagTimeout(cmd)
	}
	return upgradeDefaultTimeout
}

// newUpgradeCmd implements `muxcat upgrade`: self-update from GitHub
// releases. Confirmation follows the global contract: a huh prompt on a
// TTY unless --yes, and a hard UNSUPPORTED_OPERATION error off-TTY without
// --yes (never waiting for input). TTY table output is rendered with
// colored highlights; plain/tsv/json keep the standard contract.
func newUpgradeCmd(version string) *cobra.Command {
	c := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade muxcat to the latest or a specified release",
		Long: `Upgrade muxcat from GitHub Releases. The latest release is resolved via
the public release link, with the GitHub API as a fallback. With --version,
muxcat checks the platform entry in checksums.txt directly, without using
the API. Use --check to skip downloading and installing the binary.
Only Windows rotates the .old backup, after verifying and extracting the release.`,
		Args: cobra.NoArgs,
		Example: `  muxcat upgrade --check                  # report availability only
  muxcat upgrade --version v1.2.3 --check # check a version for this platform
  muxcat upgrade --yes                    # upgrade to the latest release
  muxcat upgrade --version v1.2.3 --yes   # pin a target version`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			rt := RuntimeFrom(cmd.Context())
			_, mode, err := resolveRenderer(cmd)
			if err != nil {
				return err
			}
			attempts, _ := cmd.Flags().GetInt("attempts")
			if attempts < 1 {
				return output.NewError(output.CodeConfigInvalid,
					"invalid --attempts value: must be at least 1", "")
			}

			color := output.ResolveColor(commandDefaults(cmd).color, FlagBool(cmd, "no-color"), rt.TTY)
			fancy := rt.TTY && mode == output.ModeTable
			theme := newUpgradeTheme(color)
			out := cmd.OutOrStdout()

			ctx, cancel := context.WithTimeout(cmd.Context(), upgradeTimeout(cmd))
			defer cancel()
			client := upgrade.NewClient()
			opts := upgrade.Options{
				Current:  version,
				Version:  FlagString(cmd, "version"),
				Attempts: attempts,
			}
			plan, err := upgrade.Resolve(ctx, client, opts)
			if err != nil {
				return err
			}
			meta := output.Meta{ElapsedMS: time.Since(start).Milliseconds()}

			if plan.UpToDate {
				msg := fmt.Sprintf("muxcat is already up to date (%s)", plan.From)
				if plan.Newer {
					msg = fmt.Sprintf("current version (%s) is newer than the latest release (%s)", plan.From, plan.To)
				}
				if fancy {
					_, _ = fmt.Fprintf(out, "%s\n", theme.success.Render("✓ "+msg))
					return nil
				}
				return RenderResult(cmd, &output.Result{Message: msg}, meta)
			}
			if FlagBool(cmd, "check") {
				if fancy {
					next := "muxcat upgrade"
					if opts.Version != "" {
						next += " --version " + plan.Tag
					}
					_, _ = fmt.Fprintf(out, "muxcat %s is available (current: %s)\nrun %s to upgrade\n",
						theme.version.Render(plan.To), theme.version.Render(plan.From),
						theme.header.Render(next))
					return nil
				}
				return RenderResult(cmd, &output.Result{Value: map[string]any{
					"current":          plan.From,
					"latest":           plan.To,
					"update_available": true,
				}}, meta)
			}

			if !FlagBool(cmd, "yes") {
				if !rt.Interactive {
					return output.NewError(output.CodeUnsupportedOperation,
						"upgrade requires confirmation but stdin is not interactive",
						"re-run with --yes to confirm the upgrade")
				}
				confirm := true
				form := huh.NewForm(huh.NewGroup(
					huh.NewConfirm().
						Title(fmt.Sprintf("Upgrade muxcat from %s to %s?", plan.From, plan.To)).
						Value(&confirm),
				))
				if err := RunPrompt(cmd, form); err != nil {
					return err
				}
				if !confirm {
					return RenderResult(cmd, &output.Result{Message: "upgrade canceled"}, meta)
				}
			}

			if fancy {
				target, err := upgrade.TargetPath()
				if err != nil {
					return err
				}
				opts.Target = target
				_, _ = fmt.Fprintf(out, "%-10s%s\n", "upgrade:", theme.version.Render(plan.From+" → "+plan.To))
				_, _ = fmt.Fprintf(out, "%-10s%s\n", "package:", theme.path.Render(plan.Asset))
				_, _ = fmt.Fprintf(out, "%-10s%s\n", "location:", theme.path.Render(target))
			}

			bar := upgrade.NewBar(cmd.ErrOrStderr(), rt.TTY && mode != output.ModeJSON, fancy && color)
			res, err := upgrade.Apply(ctx, client, plan, opts, bar.Update)
			bar.Finish()
			if err != nil {
				return err
			}
			meta.ElapsedMS = time.Since(start).Milliseconds()
			if fancy {
				_, _ = fmt.Fprintf(out, "%s\n", theme.success.Render("✓ upgrade complete"))
				if res.Backup != "" {
					_, _ = fmt.Fprintf(out, "%-10s%s\n", "backup:", theme.path.Render(res.Backup))
				}
				return nil
			}
			return RenderResult(cmd, &output.Result{Value: map[string]any{
				"from":         res.From,
				"to":           res.To,
				"asset":        res.Asset,
				"installed_to": res.InstalledTo,
				"backup":       res.Backup,
			}}, meta)
		},
	}
	c.Flags().Bool("check", false, "check for updates without upgrading")
	c.Flags().String("version", "", "target version with optional v prefix (default: latest release)")
	c.Flags().Int("attempts", upgrade.DefaultAttempts, "maximum attempts per HEAD lookup, API lookup and asset download (1 disables retries)")
	return c
}
