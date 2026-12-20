package plugin

// launchSpec is what the supervisor tells the launcher.
type launchSpec struct {
	// Probe asks the launcher to check the controls and report instead of
	// running a plugin.
	Probe bool `json:"probe,omitempty"`
	// Strict makes any control that cannot be applied fatal. The insecure
	// development mode clears it.
	Strict       bool     `json:"strict,omitempty"`
	CPUSeconds   uint64   `json:"cpu"`
	MemoryBytes  uint64   `json:"mem"`
	MaxProcesses uint64   `json:"nproc"`
	MaxOpenFiles uint64   `json:"nofile"`
	WorkDir      string   `json:"workdir"`
	ReadOnly     []string `json:"ro,omitempty"`
	// Network lets the plugin reach the network: it keeps the network of
	// the server, may connect sockets, and may read what resolving names
	// and checking certificates need.
	Network bool `json:"net,omitempty"`
	// Ports are the TCP ports a plugin with network access may connect to,
	// when Landlock can filter them.
	Ports []uint16 `json:"ports,omitempty"`
	// BinaryPath is the plugin binary, for the platforms that exec it by
	// path. On Linux the launcher receives it as a file descriptor.
	BinaryPath string `json:"-"`
}

// probeReport is what the launcher reports in probe mode.
type probeReport struct {
	Error    string `json:"error,omitempty"`
	Landlock int    `json:"landlock"`
}
