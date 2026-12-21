//go:build !linux

package plugin

import (
	"context"
	"os"
	"os/exec"

	"github.com/pkg/errors"
)

// isolation outside Linux: none of the controls exist, so plugins only run
// in insecure development mode.
type isolation struct {
	secure bool
}

func resolveIsolation(string) (isolation, error) {
	return isolation{}, errors.New("the isolation of plugins is only implemented on Linux")
}

func (isolation) probe(context.Context, string) error {
	return errors.New("the isolation of plugins is only implemented on Linux")
}

func (isolation) chown(string) error { return nil }

func (isolation) boundsPorts() bool { return false }

func (isolation) boundsProcesses() bool { return false }

func (isolation) degraded() isolation { return isolation{} }

func (isolation) launcherCmd(spec launchSpec, env []string, _, _ *os.File) (*exec.Cmd, error) {
	cmd := exec.Command(spec.BinaryPath)
	cmd.Env = env
	cmd.Dir = spec.WorkDir

	return cmd, nil
}

// binaryPath is the path the checksum is computed on.
func binaryPath(f *os.File) string {
	return f.Name()
}
