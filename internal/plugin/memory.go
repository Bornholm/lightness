package plugin

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/pkg/errors"
)

// memoryInterval is the time between two measures of the memory of a plugin.
// A plugin that grows faster than this is bounded by the host or by the
// container alone.
const memoryInterval = time.Second

// memoryAttempts is how many measures in a row may fail before the supervisor
// stops a plugin whose memory it can no longer bound.
const memoryAttempts = 5

// watchMemory stops the plugin when it holds more memory than the cap of its
// descriptor. It returns once that process is gone. It runs from the start of
// the process: until the plugin is ready, starting receives why it stopped.
// It acts on the process and not through client, which go-plugin locks until
// the plugin answered.
func (s *Supervisor) watchMemory(p *proc, client *goplugin.Client, run *cmdRunner, pid int, insecure bool, starting *atomic.Pointer[string]) {
	ticker := time.NewTicker(memoryInterval)
	defer ticker.Stop()

	limit := p.desc.Limits.ResidentBytes
	failures := 0

	stop := func(reason string, cause error) {
		starting.Store(&reason)
		_, _ = s.crashed(p, client, reason, cause, false)
		_ = run.Kill(context.Background())
	}

	for {
		select {
		case <-run.done:
			return
		case <-ticker.C:
		}

		used, err := residentMemory(pid)
		if err != nil {
			// The process may be ending.
			if failures++; failures < memoryAttempts || run.exited() {
				continue
			}

			if insecure {
				s.log.Warn("plugin memory not bounded", "plugin", p.desc.ID, "reason", err.Error())
				return
			}

			s.log.Warn("plugin stopped, its memory cannot be measured", "plugin", p.desc.ID, "reason", err.Error())
			stop("the memory of the plugin cannot be measured", err)

			return
		}
		failures = 0

		// A process that ended gave its number back: the measure may be the
		// one of another.
		if used <= limit || run.exited() {
			continue
		}

		s.log.Warn("plugin stopped for its memory", "plugin", p.desc.ID, "resident_bytes", used, "limit_bytes", limit)
		stop(fmt.Sprintf("memory limit exceeded: %d MiB held, %d MiB allowed", used>>20, limit>>20), errors.New("memory limit"))

		return
	}
}
