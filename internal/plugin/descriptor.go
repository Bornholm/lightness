package plugin

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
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
	// them for the authorization of calls; the process itself has no network.
	Destinations []string `json:"destinations,omitempty" yaml:"destinations,omitempty"`
}

// Limits bounds the resources of a plugin process. A zero field takes its
// default.
type Limits struct {
	// CPUSeconds is the CPU time of the process over its whole life. Past it
	// the kernel kills the process, and the supervisor starts it again for
	// the next call.
	CPUSeconds int `json:"cpu_seconds" yaml:"cpu_seconds"`
	// MemoryBytes is the address space of the process (RLIMIT_AS). A Go
	// program reserves more address space than it uses: keep it above 1 GiB.
	MemoryBytes int64 `json:"memory_bytes" yaml:"memory_bytes"`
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
		d.Limits.MaxOpenFiles < 0 || d.Limits.Concurrency < 0 {
		return errors.New("limits must not be negative")
	}
	d.Limits = d.Limits.withDefaults()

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
