package nacos

import (
	"encoding/json"
	"time"

	"github.com/spf13/cobra"

	"github.com/ravenmk2/muxcat/internal/cli"
	"github.com/ravenmk2/muxcat/internal/output"
)

func newServiceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "service",
		Short: "Browse Nacos services",
		Long: `Browse Nacos services (naming/discovery registry). ls lists
the services of the namespace, show details one service. Services
are addressed by name plus group (-g, default DEFAULT_GROUP) and
namespace (--namespace, alias --ns, default public).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(
		newServiceLsCmd(),
		newServiceShowCmd(),
	)
	return c
}

func newServiceLsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ls",
		Short: "List services in the namespace",
		Long:  "List matching services across pages up to --limit (0 reads all pages).",
		Args:  cobra.NoArgs,
		Example: `  muxcat nacos service ls
  muxcat nacos service ls -g BIZ_GROUP --limit 20 --json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			name, conn, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			namespace := namespaceOf(cmd, conn)
			limit := cli.FlagLimit(cmd)
			if err := cl.ensureReady(cmd.Context()); err != nil {
				return err
			}
			rows, truncated, err := collectPages(limit, func(page, size int) (*listPage, error) {
				return cl.api().serviceList(cmd.Context(), namespace, cli.FlagString(cmd, "group"), page, size)
			})
			result := &output.Result{Columns: []string{"service", "group"}, Rows: rows, CellStyle: cellStyle}
			if err != nil {
				if len(rows) == 0 {
					return err
				}
				return cli.RenderPartial(cmd, result, meta(name, start, true), err)
			}
			return cli.RenderResult(cmd, result, meta(name, start, truncated))
		},
	}
	c.Flags().StringP("group", "g", "", "service group (2.x defaults to DEFAULT_GROUP)")
	addNamespaceFlag(c)
	return c
}

func newServiceShowCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "show <serviceName>",
		Short: "Show a service's detail",
		Args:  cli.ExactArgs(1, "<serviceName>", "serviceName"),
		Example: `  muxcat nacos service show order-service
  muxcat nacos service show order-service -g BIZ_GROUP --namespace staging --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if err := cl.ensureReady(cmd.Context()); err != nil {
				return err
			}
			detail, err := cl.api().serviceDetail(cmd.Context(), args[0], groupOf(cmd), namespaceOf(cmd, conn))
			if err != nil {
				return err
			}
			res := &output.Result{JSONData: detail}
			if b, err := json.MarshalIndent(detail, "", "  "); err == nil {
				res.Value = string(b)
				res.Syntax = "json"
			}
			return cli.RenderResult(cmd, res, meta(name, start, false))
		},
	}
	c.Flags().StringP("group", "g", "", "service group (default DEFAULT_GROUP)")
	addNamespaceFlag(c)
	return c
}

func newInstanceCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "instance",
		Short: "Browse Nacos service instances",
		Long: `Browse the instances registered under a Nacos service.
instance ls lists ip/port/weight/healthy/enabled per instance of a
service, addressed by name plus group (-g, default DEFAULT_GROUP)
and namespace (--namespace, alias --ns, default public).`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	c.AddCommand(newInstanceLsCmd())
	return c
}

func newInstanceLsCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ls <serviceName>",
		Short: "List the instances of a service",
		Args:  cli.ExactArgs(1, "<serviceName>", "serviceName"),
		Example: `  muxcat nacos instance ls order-service
  muxcat nacos instance ls order-service -g BIZ_GROUP --namespace staging --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			start := time.Now()
			name, conn, cl, err := openForCmd(cmd)
			if err != nil {
				return err
			}
			if err := cl.ensureReady(cmd.Context()); err != nil {
				return err
			}
			hosts, err := cl.api().instanceList(cmd.Context(), args[0], groupOf(cmd), namespaceOf(cmd, conn))
			if err != nil {
				return err
			}
			rows := make([][]any, 0, len(hosts))
			for _, h := range hosts {
				rows = append(rows, []any{h.IP, h.Port, h.Weight, h.Healthy, h.Enabled})
			}
			rows, truncated := output.ApplyLimit(rows, cli.FlagLimit(cmd))
			return cli.RenderResult(cmd, &output.Result{
				Columns:   []string{"ip", "port", "weight", "healthy", "enabled"},
				Rows:      rows,
				CellStyle: cellStyle,
			}, meta(name, start, truncated))
		},
	}
	c.Flags().StringP("group", "g", "", "service group (default DEFAULT_GROUP)")
	addNamespaceFlag(c)
	return c
}
