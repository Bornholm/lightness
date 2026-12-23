package plugin

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"

	"github.com/pkg/errors"
)

// cmdRunner runs a plugin process for go-plugin. It differs from the runner
// go-plugin ships in that the command is built by the supervisor, with the
// isolation of the platform, rather than from the path of the binary.
type cmdRunner struct {
	cmd    *exec.Cmd
	name   string
	stdout io.ReadCloser
	stderr io.ReadCloser

	// afterStart runs once the process started, to close the descriptors
	// the child inherited.
	afterStart func()

	waitOnce sync.Once
	waitErr  error
	// done is closed once the process ended and was waited for.
	done chan struct{}
}

func newCmdRunner(name string, cmd *exec.Cmd, afterStart func()) (*cmdRunner, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return &cmdRunner{cmd: cmd, name: name, stdout: stdout, stderr: stderr, afterStart: afterStart, done: make(chan struct{})}, nil
}

func (r *cmdRunner) Start(context.Context) error {
	err := r.cmd.Start()
	if r.afterStart != nil {
		r.afterStart()
	}

	return errors.WithStack(err)
}

func (r *cmdRunner) Wait(context.Context) error {
	r.waitOnce.Do(func() {
		r.waitErr = r.cmd.Wait()
		close(r.done)
	})

	return r.waitErr
}

func (r *cmdRunner) exited() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// Kill kills the process. In a PID namespace the plugin is its init, so the
// kernel kills every process it started along with it.
func (r *cmdRunner) Kill(context.Context) error {
	if r.cmd.Process == nil {
		return nil
	}

	if err := r.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errors.WithStack(err)
	}

	return nil
}

func (r *cmdRunner) Diagnose(context.Context) string { return "" }
func (r *cmdRunner) Stdout() io.ReadCloser           { return r.stdout }
func (r *cmdRunner) Stderr() io.ReadCloser           { return r.stderr }
func (r *cmdRunner) Name() string                    { return r.name }

func (r *cmdRunner) ID() string {
	if r.cmd.Process == nil {
		return ""
	}

	return strconv.Itoa(r.cmd.Process.Pid)
}

// The plugin and the server share the filesystem, so addresses need no
// translation.
func (r *cmdRunner) PluginToHost(network, addr string) (string, string, error) {
	return network, addr, nil
}

func (r *cmdRunner) HostToPlugin(network, addr string) (string, string, error) {
	return network, addr, nil
}
