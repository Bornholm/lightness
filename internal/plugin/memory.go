package plugin

import (
	"fmt"
	"strconv"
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

// measurable tells why the memory of a process that just started cannot be
// measured, after a few tries.
func measurable(client *goplugin.Client) (pid int, err error) {
	pid, err = strconv.Atoi(client.ID())
	if err != nil {
		return 0, errors.WithStack(err)
	}

	for attempt := 0; attempt < 3; attempt++ {
		if _, err = residentMemory(pid); err == nil {
			return pid, nil
		}
		time.Sleep(20 * time.Millisecond)
	}

	return 0, err
}

// watchMemory stops the plugin when it holds more memory than the cap of its
// descriptor. It returns once that process is gone.
func (s *Supervisor) watchMemory(p *proc, client *goplugin.Client, pid int) {
	ticker := time.NewTicker(memoryInterval)
	defer ticker.Stop()

	limit := p.desc.Limits.ResidentBytes
	failures := 0

	for range ticker.C {
		p.mu.Lock()
		current := p.client == client
		p.mu.Unlock()

		if !current || client.Exited() {
			return
		}

		used, err := residentMemory(pid)
		if err != nil {
			// The process may be ending.
			if failures++; failures < memoryAttempts || client.Exited() {
				continue
			}

			s.log.Warn("plugin stopped, its memory cannot be measured", "plugin", p.desc.ID, "reason", err.Error())
			_, _ = s.crashed(p, client, "the memory of the plugin cannot be measured", err, false)

			return
		}
		failures = 0

		// A process that ended gave its number back: the measure may be the
		// one of another.
		if used <= limit || client.Exited() {
			continue
		}

		s.log.Warn("plugin stopped for its memory", "plugin", p.desc.ID, "resident_bytes", used, "limit_bytes", limit)
		_, _ = s.crashed(p, client, fmt.Sprintf("memory limit exceeded: %d MiB held, %d MiB allowed", used>>20, limit>>20),
			errors.New("memory limit"), false)

		return
	}
}
