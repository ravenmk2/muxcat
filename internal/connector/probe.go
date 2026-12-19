package connector

import (
	"context"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/ravenmk2/muxcat/internal/config"
	"github.com/ravenmk2/muxcat/internal/output"
)

// ProbeOptions carries the command defaults without sharing Cobra state.
type ProbeOptions struct {
	Timeout time.Duration
	Stderr  io.Writer
	Batch   bool
}

// Probe captures a single named connection in a read-only configuration snapshot.
type Probe struct {
	Name, Instance string
	Run            func(context.Context, time.Duration) error
}

type ProbeFactory func() ([]Probe, error)

func LoadProbes(kind string) ([]Probe, error) {
	f, ok := factories[kind]
	if !ok {
		return nil, output.NewError(output.CodeConnectorUnknown, "unknown connector", "run muxcat connector ls")
	}
	return f.probes()
}

// Probes adapts the same typed check used by conn add and conn test.
// Only errors cross the boundary. Server metadata and retry diagnostics
// must never be copied into the batch report.
func Probes[I, C any, T ~config.Connector[I, C]](store config.Store[I, C],
	queryTimeout func(C, time.Duration) (time.Duration, error),
	probe func(context.Context, ProbeOptions, *T, string, C, time.Time) (*output.Result, error),
) ProbeFactory {
	return func() ([]Probe, error) {
		cfg, err := store.Inspect()
		if err != nil || cfg == nil {
			return nil, err
		}
		snapshot := T(*cfg)
		probes := make([]Probe, 0, len(cfg.Connections))
		for _, name := range slices.Sorted(maps.Keys(cfg.Connections)) {
			conn := cfg.Connections[name]
			instance := store.InstanceOf(conn)
			run := func(ctx context.Context, timeout time.Duration) error {
				inst, ok := cfg.Instances[instance]
				if !ok {
					return output.NewError(output.CodeConfigInvalid, "referenced instance is missing", "")
				}
				if store.ValidateInstance != nil {
					if err := store.ValidateInstance(inst); err != nil {
						return err
					}
				}
				// A probe may issue several requests, including retries.
				// Give the entire check one deadline, honoring saved overrides.
				timeout, err := queryTimeout(conn, timeout)
				if err != nil {
					return err
				}
				if timeout <= 0 {
					return output.NewError(output.CodeConfigInvalid, "invalid connection timeout", "")
				}
				ctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				opts := ProbeOptions{Timeout: timeout, Stderr: io.Discard, Batch: true}
				_, err = probe(ctx, opts, &snapshot, name, conn, time.Now())
				if err != nil && ctx.Err() == context.DeadlineExceeded {
					return output.NewError(output.CodeTimeout, "connection test timed out", "")
				}
				return err
			}
			probes = append(probes, Probe{Name: name, Instance: instance, Run: run})
		}
		return probes, nil
	}
}
