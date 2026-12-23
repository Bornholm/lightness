package plugin

import (
	"fmt"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/pkg/errors"
)

// memoryInterval is the time between two measures of the memory of a plugin.
// A plugin that grows faster than this is bounded by the host or by the
// container alone.
const memoryInterval = time.Second

// watchMemory stops the plugin when it holds more memory than the cap of its
// descriptor. It returns once that process is gone.
func (s *Supervisor) watchMemory(p *proc, client *goplugin.Client, pid int) {
	ticker := time.NewTicker(memoryInterval)
	defer ticker.Stop()

	limit := p.desc.Limits.ResidentBytes
	failed := false

	for range ticker.C {
		p.mu.Lock()
		current := p.client == client
		p.mu.Unlock()

		if !current || client.Exited() {
			return
		}

		used, err := residentMemory(pid)
		if err != nil {
			// The process may be ending. A failure that lasts is said once.
			if failed {
				continue
			}
			failed = true
			s.log.Warn("plugin memory not measured", "plugin", p.desc.ID, "reason", err.Error())

			continue
		}
		failed = false

		if used <= limit {
			continue
		}

		s.log.Warn("plugin stopped for its memory", "plugin", p.desc.ID, "resident_bytes", used, "limit_bytes", limit)
		_, _ = s.crashed(p, client, fmt.Sprintf("memory limit exceeded: %d MiB held, %d MiB allowed", used>>20, limit>>20),
			errors.New("memory limit"), false)

		return
	}
}
