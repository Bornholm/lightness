package plugin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"go.yaml.in/yaml/v3"
)

// Descriptor is what the operator declares about one plugin, in one JSON or
// YAML file of the plugins directory. The administration interface never
// writes it: deploying a binary and pinning its checksum is the operator's
// job.
type Descriptor struct {
	// ID names the plugin in logs and in the administration interface.
	ID string `json:"id" yaml:"id"`
	// Path is the binary. A relative path is resolved against the directory
	// of the descriptor.
	Path string `json:"path" yaml:"path"`
	// SHA256 is the hex checksum of the binary. A binary with another
	// checksum is never launched.
	SHA256 string `json:"sha256" yaml:"sha256"`
	// Version is the version the operator deployed, for display.
	Version string `json:"version" yaml:"version"`
	// User is the system account the plugin runs as: a name or uid:gid.
	// Switching to it requires the server to run as root.
	User string `json:"user,omitempty" yaml:"user,omitempty"`
	// Limits bounds the resources of the plugin process.
	Limits Limits `json:"limits" yaml:"limits"`
	// Destinations lists the outgoing destinations the operator approved for
	// tools that transmit or modify external state. The supervisor carries
	// them for the authorization of calls.
	Destinations []string `json:"destinations,omitempty" yaml:"destinations,omitempty"`
	// Network, when set, lets the plugin reach the network. Without it the
	// process has none.
	Network *Network `json:"network,omitempty" yaml:"network,omitempty"`
	// DataDir is a directory the plugin keeps from one launch to the next,
	// the only place it may write besides its ephemeral work directory. A
	// relative path is resolved against the directory of the descriptor. The
	// supervisor creates it when its parent exists.
	DataDir string `json:"data_dir,omitempty" yaml:"data_dir,omitempty"`
	// ReadOnly lists absolute paths of the host the plugin may read, and
	// run, such as a model or a command. A path that does not exist is
	// reported and does not stop the plugin.
	ReadOnly []string `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	// Settings are values for the plugin from the operator, such as the
	// address of a service. Each call carries them, as a JSON object. The
	// administration does not show them.
	Settings map[string]any `json:"settings,omitempty" yaml:"settings,omitempty"`

	// deployment is Settings as JSON, computed by validate.
	deployment []byte
}

// Network is the access to the network the operator gives a plugin.
//
// The process shares the network of the server. Connections go to the TCP
// ports listed only, when the kernel lets Landlock filter them (Linux 6.7
// and later). The plugin dials through the dialer of the SDK, which refuses
// internal addresses except the hosts listed in AllowedHosts: that check
// runs in the plugin, whose binary the operator pinned.
type Network struct {
	// Ports are the TCP ports the plugin may connect to. Empty means 80 and
	// 443.
	Ports []int `json:"ports,omitempty" yaml:"ports,omitempty"`
	// AllowedHosts are internal host names or addresses the plugin may
	// reach, such as a search service next to the server.
	AllowedHosts []string `json:"allowed_hosts,omitempty" yaml:"allowed_hosts,omitempty"`
}

// DefaultNetworkPorts are the TCP ports of a plugin with network access
// whose descriptor lists none.
var DefaultNetworkPorts = []int{80, 443}

// maxDeploymentBytes bounds the settings of a descriptor.
const maxDeploymentBytes = 64 << 10

// Limits bounds the resources of a plugin process. A zero field takes its
// default.
type Limits struct {
	// CPUSeconds is the CPU time of the process over its whole life. Past it
	// the kernel kills the process, and the supervisor starts it again for
	// the next call.
	CPUSeconds int `json:"cpu_seconds" yaml:"cpu_seconds"`
	// CPUUnlimited lifts the limit on the CPU time, for a plugin that works
	// in the background. Zero CPUSeconds means the default, not no limit.
	CPUUnlimited bool `json:"cpu_unlimited,omitempty" yaml:"cpu_unlimited,omitempty"`
	// MemoryBytes is the address space of the process (RLIMIT_AS). A Go
	// program reserves more address space than it uses: keep it above 1 GiB.
	MemoryBytes int64 `json:"memory_bytes" yaml:"memory_bytes"`
	// ResidentBytes caps the memory the plugin and the processes it started
	// hold for real, the pages of mapped files left out: the kernel takes
	// those back when it needs them. The supervisor measures it every second
	// and stops the plugin past it. Zero means no cap.
	ResidentBytes int64 `json:"resident_bytes,omitempty" yaml:"resident_bytes,omitempty"`
	// LowPriority runs the plugin at the lowest CPU priority (nice 19), so
	// that background work leaves the processor to the server.
	LowPriority bool `json:"low_priority,omitempty" yaml:"low_priority,omitempty"`
	// MaxProcesses bounds the processes and threads of the plugin
	// (RLIMIT_NPROC). The Go runtime starts several threads.
	MaxProcesses int `json:"max_processes" yaml:"max_processes"`
	// MaxOpenFiles bounds the file descriptors of the process.
	MaxOpenFiles int `json:"max_open_files" yaml:"max_open_files"`
	// Concurrency bounds the calls in flight to the plugin.
	Concurrency int `json:"concurrency" yaml:"concurrency"`
}

// Default limits.
const (
	DefaultCPUSeconds   = 3600
	DefaultMemoryBytes  = 4 << 30
	DefaultMaxProcesses = 256
	DefaultMaxOpenFiles = 256
	DefaultConcurrency  = 4
)

func (l Limits) withDefaults() Limits {
	if l.CPUSeconds <= 0 {
		l.CPUSeconds = DefaultCPUSeconds
	}
	if l.MemoryBytes <= 0 {
		l.MemoryBytes = DefaultMemoryBytes
	}
	if l.MaxProcesses <= 0 {
		l.MaxProcesses = DefaultMaxProcesses
	}
	if l.MaxOpenFiles <= 0 {
		l.MaxOpenFiles = DefaultMaxOpenFiles
	}
	if l.Concurrency <= 0 {
		l.Concurrency = DefaultConcurrency
	}

	return l
}

var hostName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*\.?$`)

var pluginID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// validate checks the descriptor and resolves its path against dir.
func (d *Descriptor) validate(dir string) error {
	if !pluginID.MatchString(d.ID) {
		return errors.Errorf("id %q: lowercase letters, digits, - and _ only", d.ID)
	}
	if d.Path == "" {
		return errors.New("path is missing")
	}
	if !filepath.IsAbs(d.Path) {
		d.Path = filepath.Join(dir, d.Path)
	}
	d.Path = filepath.Clean(d.Path)

	d.SHA256 = strings.ToLower(strings.TrimSpace(d.SHA256))
	if sum, err := hex.DecodeString(d.SHA256); err != nil || len(sum) != 32 {
		return errors.New("sha256 must be the 64 hex digits of the checksum of the binary")
	}

	if d.Limits.CPUSeconds < 0 || d.Limits.MemoryBytes < 0 || d.Limits.MaxProcesses < 0 ||
		d.Limits.MaxOpenFiles < 0 || d.Limits.Concurrency < 0 || d.Limits.ResidentBytes < 0 {
		return errors.New("limits must not be negative")
	}
	if d.Limits.CPUUnlimited && d.Limits.CPUSeconds > 0 {
		return errors.New("limits: cpu_unlimited and cpu_seconds exclude each other")
	}
	d.Limits = d.Limits.withDefaults()

	if err := d.validateStorage(dir); err != nil {
		return err
	}

	if d.Network != nil {
		if len(d.Network.Ports) == 0 {
			d.Network.Ports = append([]int(nil), DefaultNetworkPorts...)
		}

		for _, port := range d.Network.Ports {
			if port < 1 || port > 65535 {
				return errors.Errorf("network: port %d is not a TCP port", port)
			}
		}

		for i, host := range d.Network.AllowedHosts {
			host = strings.Trim(strings.TrimSpace(host), "[]")
			if _, err := netip.ParseAddr(host); err != nil && !hostName.MatchString(host) {
				return errors.Errorf("network: allowed host %q: a host name or an address, without scheme nor port", host)
			}

			d.Network.AllowedHosts[i] = host
		}
	}

	if len(d.Settings) > 0 {
		data, err := json.Marshal(d.Settings)
		if err != nil {
			return errors.Wrap(err, "settings: not a JSON object")
		}

		if len(data) > maxDeploymentBytes {
			return errors.Errorf("settings: %d bytes at most", maxDeploymentBytes)
		}

		d.deployment = data
	}

	return nil
}

// loaded is a descriptor file as read: the descriptor, or why it was
// refused.
type loaded struct {
	Descriptor
	err error
}

// loadDescriptors reads every .json, .yaml and .yml file of dir, in name
// order. A file that cannot be read keeps its place with the error, under an
// ID taken from its name, so the administration shows it as refused.
func loadDescriptors(dir string) ([]loaded, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, errors.Wrapf(err, "read plugins directory %s", dir)
	}

	var (
		out  []loaded
		seen = map[string]bool{}
		// dataDirs are the durable directories already taken, resolved.
		dataDirs = map[string]string{}
	)
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if entry.IsDir() || (ext != ".json" && ext != ".yaml" && ext != ".yml") {
			continue
		}

		file := filepath.Join(dir, entry.Name())
		d, err := readDescriptor(file, ext)
		if err == nil {
			err = d.validate(dir)
		}
		if d.ID == "" {
			d.ID = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		}
		if err == nil && seen[d.ID] {
			err = errors.Errorf("id %q is declared by another descriptor", d.ID)
		}
		if err == nil && d.DataDir != "" {
			resolved := resolvePath(d.DataDir)
			for other, id := range dataDirs {
				if within(resolved, other) || within(other, resolved) {
					err = errors.Errorf("data_dir: the plugin %s already uses %s", id, other)
				}
			}
			if err == nil {
				dataDirs[resolved] = d.ID
			}
		}
		if err != nil {
			err = errors.Wrapf(err, "descriptor %s", entry.Name())
		} else {
			seen[d.ID] = true
		}

		out = append(out, loaded{Descriptor: d, err: err})
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out, nil
}

func readDescriptor(file, ext string) (Descriptor, error) {
	var d Descriptor

	data, err := os.ReadFile(file)
	if err != nil {
		return d, errors.WithStack(err)
	}

	if ext == ".json" {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()

		return d, errors.Wrap(dec.Decode(&d), "decode JSON")
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)

	return d, errors.Wrap(dec.Decode(&d), "decode YAML")
}
