//go:build linux

package plugin

import (
	"os"
	"unsafe"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// Access rights a rule on a regular file may carry; the others only apply to
// directories.
const landlockFileAccess = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

// landlockRuleNetPort and landlockNetPortAttr are the rule on a TCP port of
// Landlock ABI 4, struct landlock_net_port_attr, which x/sys lacks.
const landlockRuleNetPort = 2

type landlockNetPortAttr struct {
	AllowedAccess uint64
	Port          uint64
}

// landlockFS returns the filesystem rights a given Landlock ABI knows.
func landlockFS(abi int) uint64 {
	rights := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		rights |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		rights |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		rights |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}

	return rights
}

// restrictFilesystem confines the process, and the plugin it becomes, with
// Landlock: it may read and run its own binary and the shared libraries of
// the system, read and write its work directory and a few devices, and
// nothing else but its durable directory and the read-only paths of its
// descriptor. When the ABI allows it, outgoing TCP but to the ports of a
// plugin with network access, incoming TCP, abstract
// Unix sockets out of the domain, signals out of the domain and connections
// to named Unix sockets are denied as well. It returns the ABI version, zero
// when the kernel has no Landlock.
func restrictFilesystem(spec launchSpec) (int, error) {
	abiVersion, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errors.Wrap(errno, "Landlock is not available")
	}
	abi := int(abiVersion)

	fs := landlockFS(abi)
	attr := unix.LandlockRulesetAttr{Handled_access_fs: fs}
	if abi >= 4 {
		attr.Handled_access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
	}
	if abi >= 6 {
		attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
	}

	// Rights newer than this code knows the ABI of are tried first, and
	// dropped if the kernel refuses them.
	extended := attr
	extended.Handled_access_fs |= unix.LANDLOCK_ACCESS_FS_RESOLVE_UNIX
	ruleset, err := createRuleset(&extended)
	if err == nil {
		fs = extended.Handled_access_fs
	} else if ruleset, err = createRuleset(&attr); err != nil {
		return abi, errors.Wrap(err, "create the ruleset")
	}
	defer func() { _ = unix.Close(ruleset) }()

	all := fs
	read := fs & (unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_EXECUTE)
	device := fs & (unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE)

	if err := addRule(ruleset, spec.WorkDir, all); err != nil {
		return abi, errors.Wrap(err, "allow the work directory")
	}
	if spec.DataDir != "" {
		// Plain files and directories: nothing to run, no socket, no device.
		data := fs &^ (unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
			unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
			unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV |
			unix.LANDLOCK_ACCESS_FS_RESOLVE_UNIX)
		if err := addRule(ruleset, spec.DataDir, data); err != nil {
			return abi, errors.Wrap(err, "allow the data directory")
		}
	}
	for _, path := range append(append([]string(nil), spec.ReadOnly...), spec.Extra...) {
		if err := addRule(ruleset, path, read); err != nil && !os.IsNotExist(err) && !os.IsPermission(err) {
			return abi, errors.Wrapf(err, "allow %s", path)
		}
	}
	for _, path := range []string{"/dev/null", "/dev/zero", "/dev/urandom"} {
		if err := addRule(ruleset, path, device); err != nil && !os.IsNotExist(err) {
			return abi, errors.Wrapf(err, "allow %s", path)
		}
	}
	if spec.Network && attr.Handled_access_net != 0 {
		for _, port := range spec.Ports {
			rule := landlockNetPortAttr{AllowedAccess: unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, Port: uint64(port)}
			if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset),
				landlockRuleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
				return abi, errors.Wrapf(errno, "allow the TCP port %d", port)
			}
		}
	}
	if !spec.Probe {
		if err := addRuleFD(ruleset, binaryFD, fs&(unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_EXECUTE)); err != nil {
			return abi, errors.Wrap(err, "allow the plugin binary")
		}
	}

	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset), 0, 0); errno != 0 {
		return abi, errors.Wrap(errno, "restrict the process")
	}

	return abi, nil
}

// boundsPorts tells whether Landlock can bound the TCP ports a plugin with
// network access connects to: ABI 4, Linux 6.7.
func (isolation) boundsPorts() bool {
	abi, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)

	return errno == 0 && abi >= 4
}

func createRuleset(attr *unix.LandlockRulesetAttr) (int, error) {
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(attr)), unsafe.Sizeof(*attr), 0)
	if errno != 0 {
		return -1, errno
	}

	return int(fd), nil
}

func addRule(ruleset int, path string, access uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()

	return addRuleFD(ruleset, fd, access)
}

func addRuleFD(ruleset, fd int, access uint64) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		access &= landlockFileAccess
	}
	if access == 0 {
		return nil
	}

	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset),
		unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return errno
	}

	return nil
}
