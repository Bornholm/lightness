//go:build linux

package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// The supervisor does not exec a plugin binary directly. It execs its own
// executable (/proc/self/exe) under the name launcherArg0, inside new
// namespaces and as the plugin's account; the init function below then takes
// over before main, applies what exec.Cmd cannot (resource limits,
// no_new_privs, Landlock), and replaces itself with the plugin binary through
// the file descriptor the supervisor checked. So the bytes that run are the
// bytes whose SHA-256 was verified, and every limit is in place before the
// first instruction of the plugin.
const launcherArg0 = "lightness-plugin-launcher"

// File descriptors the launcher receives: a pipe to report to the supervisor,
// then the plugin binary.
const (
	reportFD = 3
	binaryFD = 4
)

func init() {
	if len(os.Args) == 2 && os.Args[0] == launcherArg0 {
		os.Exit(runLauncher(os.Args[1]))
	}
}

// isolation is the launch configuration of one account.
type isolation struct {
	// uid and gid are the account of the plugin, when one is configured.
	uid, gid int
	hasUser  bool
	// secure is false in insecure development mode after a failed probe:
	// the plugin runs without namespaces and with best-effort limits.
	secure bool
}

// resolveIsolation decides how plugins of the given account are launched,
// and returns why the controls cannot be applied if they cannot.
func resolveIsolation(account string) (isolation, error) {
	iso := isolation{secure: true}

	if account != "" {
		uid, gid, err := lookupAccount(account)
		if err != nil {
			return iso, err
		}
		iso.uid, iso.gid, iso.hasUser = uid, gid, true
	}

	switch euid := os.Geteuid(); {
	case iso.hasUser && euid != 0:
		return iso, errors.Errorf("switching to the account %q requires the server to run as root", account)
	case !iso.hasUser && euid == 0:
		return iso, errors.New("the server runs as root: the plugin needs a dedicated account (user field of the descriptor)")
	}

	return iso, nil
}

func lookupAccount(account string) (int, int, error) {
	if uidStr, gidStr, ok := strings.Cut(account, ":"); ok {
		uid, err1 := strconv.Atoi(uidStr)
		gid, err2 := strconv.Atoi(gidStr)
		if err1 != nil || err2 != nil || uid <= 0 || gid <= 0 {
			return 0, 0, errors.Errorf("account %q: expected a name or uid:gid other than root", account)
		}

		return uid, gid, nil
	}

	u, err := user.Lookup(account)
	if err != nil {
		return 0, 0, errors.Wrapf(err, "account %q", account)
	}

	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil || uid == 0 {
		return 0, 0, errors.Errorf("account %q: unusable uid or gid", account)
	}

	return uid, gid, nil
}

// sysProcAttr returns the process attributes of a launch: a network
// namespace with no interface unless the plugin has network access, a PID
// namespace so that killing the plugin
// kills everything it started, and the identity of the plugin. A server that
// is not root gets these namespaces from a user namespace that maps only its
// own uid and gid.
func (iso isolation) sysProcAttr(network bool) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}

	if iso.hasUser {
		attr.Credential = &syscall.Credential{Uid: uint32(iso.uid), Gid: uint32(iso.gid), Groups: []uint32{}}
	}

	if !iso.secure {
		return attr
	}

	attr.Cloneflags = syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS
	if !network {
		attr.Cloneflags |= syscall.CLONE_NEWNET
	}

	if !iso.hasUser {
		uid, gid := os.Getuid(), os.Getgid()
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
		attr.GidMappingsEnableSetgroups = false
	}

	return attr
}

// degraded is the isolation of the insecure development mode: no
// namespace, limits on a best-effort basis, and the account only if the
// server can switch to it.
func (iso isolation) degraded() isolation {
	iso.secure = false
	if os.Geteuid() != 0 {
		iso.hasUser = false
	}

	return iso
}

// boundsProcesses tells whether RLIMIT_NPROC can apply. The kernel counts
// the processes of a uid within a user namespace: without a namespace of its
// own or an account of its own, the plugin would share the count of the
// server's uid and could not even start its threads.
func (iso isolation) boundsProcesses() bool {
	return iso.secure || iso.hasUser
}

// chown gives the work directory to the plugin's account.
func (iso isolation) chown(path string) error {
	if !iso.hasUser {
		return nil
	}

	return errors.WithStack(os.Chown(path, iso.uid, iso.gid))
}

// systemReadOnly lists what a dynamically linked binary needs to start. A
// static Go binary needs none of it.
var systemReadOnly = []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64", "/etc/ld.so.cache"}

// networkReadOnly lists what resolving names and checking certificates read,
// for a plugin with network access.
var networkReadOnly = []string{
	"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/gai.conf",
	"/etc/ssl", "/etc/pki", "/etc/ca-certificates", "/usr/share/ca-certificates",
	"/usr/local/share/ca-certificates",
}

// launcherCmd builds the command that runs the launcher.
func (iso isolation) launcherCmd(spec launchSpec, env []string, report, binary *os.File) (*exec.Cmd, error) {
	spec.Strict = iso.secure
	spec.ReadOnly = systemReadOnly
	if spec.Network {
		spec.ReadOnly = append(append([]string(nil), systemReadOnly...), networkReadOnly...)
	}

	data, err := json.Marshal(spec)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// /proc/self/exe stays valid even if the server binary was replaced on
	// disk since it started.
	cmd := exec.Command("/proc/self/exe", base64.RawURLEncoding.EncodeToString(data))
	cmd.Args[0] = launcherArg0
	cmd.Env = env
	cmd.Dir = spec.WorkDir
	cmd.SysProcAttr = iso.sysProcAttr(spec.Network)
	cmd.ExtraFiles = []*os.File{report, binary}

	return cmd, nil
}

// probe launches the launcher in probe mode with the controls of iso, and
// returns why they cannot be applied, if they cannot.
func (iso isolation) probe(ctx context.Context, tempDir string) (err error) {
	workDir, err := os.MkdirTemp(tempDir, "lightness-plugin-probe-")
	if err != nil {
		return errors.WithStack(err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	if err := iso.chown(workDir); err != nil {
		return err
	}

	r, w, err := os.Pipe()
	if err != nil {
		return errors.WithStack(err)
	}
	defer r.Close()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		w.Close()
		return errors.WithStack(err)
	}
	defer devNull.Close()

	spec := launchSpec{
		Probe:        true,
		CPUSeconds:   DefaultCPUSeconds,
		MemoryBytes:  DefaultMemoryBytes,
		MaxProcesses: DefaultMaxProcesses,
		MaxOpenFiles: DefaultMaxOpenFiles,
		WorkDir:      workDir,
	}

	cmd, err := iso.launcherCmd(spec, []string{"TMPDIR=" + workDir}, w, devNull)
	if err != nil {
		w.Close()
		return err
	}

	if err := cmd.Start(); err != nil {
		w.Close()
		return errors.Wrap(err, "start an isolated process")
	}
	w.Close()

	// The probe answers in milliseconds; a probe that hangs is killed.
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()
	timer := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()

	out, _ := io.ReadAll(io.LimitReader(r, 64<<10))
	waitErr := cmd.Wait()

	var report probeReport
	if err := json.Unmarshal(bytes.TrimSpace(out), &report); err != nil {
		return errors.Errorf("the isolation probe did not report (%v)", waitErr)
	}
	if report.Error != "" {
		return errors.New(report.Error)
	}

	return nil
}

// runLauncher is the launcher, in the child process. It returns an exit code
// only on failure; on success it never returns, the plugin replaces it.
func runLauncher(arg string) int {
	// no_new_privs, Landlock and seccomp apply to the calling thread, and
	// exec carries over the restrictions of the thread that calls it: all of
	// it happens on one thread. During init the main goroutine is locked to
	// the main thread already; this says it.
	runtime.LockOSThread()

	report := os.NewFile(reportFD, "report")

	fail := func(format string, args ...any) int {
		msg := fmt.Sprintf(format, args...)
		_ = json.NewEncoder(report).Encode(probeReport{Error: msg})
		fmt.Fprintln(os.Stderr, "lightness plugin launcher:", msg)

		return 125
	}

	data, err := base64.RawURLEncoding.DecodeString(arg)
	if err != nil {
		return fail("decode the launch spec: %v", err)
	}

	var spec launchSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fail("decode the launch spec: %v", err)
	}

	check := func(what string, err error) bool {
		if err == nil || !spec.Strict {
			return true
		}

		fail("%s: %v", what, err)

		return false
	}

	if !check("set resource limits", setLimits(spec)) {
		return 125
	}
	if spec.LowPriority {
		// On Linux the priority belongs to the thread, this one, which exec
		// makes the main thread of the plugin.
		if !check("lower the priority", unix.Setpriority(unix.PRIO_PROCESS, 0, 19)) {
			return 125
		}
	}
	if !check("set no_new_privs", unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)) {
		return 125
	}

	abi, err := restrictFilesystem(spec)
	if !check("restrict the filesystem with Landlock", err) {
		return 125
	}

	if !check("filter sockets with seccomp", filterSockets(spec.Network)) {
		return 125
	}

	if spec.Strict {
		if err := verifyStorage(spec); err != nil {
			return fail("%v", err)
		}
	}

	if spec.Probe {
		if err := verifyIsolation(spec, abi); err != nil {
			return fail("%v", err)
		}
		_ = json.NewEncoder(report).Encode(probeReport{Landlock: abi})

		return 0
	}

	// Neither the report pipe nor the descriptor of the binary must reach
	// the plugin. The kernel opens the binary before closing them.
	unix.CloseOnExec(reportFD)
	unix.CloseOnExec(binaryFD)

	err = unix.Exec(fmt.Sprintf("/proc/self/fd/%d", binaryFD), []string{"plugin"}, os.Environ())

	return fail("exec the plugin: %v", err)
}

func setLimits(spec launchSpec) error {
	limits := []struct {
		resource int
		value    uint64
	}{
		{unix.RLIMIT_CORE, 0},
		{unix.RLIMIT_CPU, spec.CPUSeconds},
		{unix.RLIMIT_AS, spec.MemoryBytes},
		{unix.RLIMIT_NPROC, spec.MaxProcesses},
		{unix.RLIMIT_NOFILE, spec.MaxOpenFiles},
	}

	for _, l := range limits {
		if l.value == 0 && (l.resource == unix.RLIMIT_NPROC || l.resource == unix.RLIMIT_CPU) {
			continue
		}
		rlim := unix.Rlimit{Cur: l.value, Max: l.value}
		if err := unix.Setrlimit(l.resource, &rlim); err != nil {
			return errors.Wrapf(err, "resource %d", l.resource)
		}
	}

	return nil
}

// verifyStorage checks, from inside, that the durable directory takes files
// and that the paths declared read-only do not.
func verifyStorage(spec launchSpec) error {
	if spec.DataDir != "" {
		name, err := createProbeFile(spec.DataDir)
		if err != nil {
			return errors.Wrap(err, "the data directory cannot be written by the account of the plugin")
		}
		if err := os.Remove(name); err != nil {
			return errors.Wrap(err, "the data directory does not let files be removed")
		}
	}

	for _, path := range spec.Extra {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return errors.Wrap(err, "read_only")
		}

		if info.IsDir() {
			if name, err := createProbeFile(path); err == nil {
				_ = os.Remove(name)
				return errors.Errorf("read_only: %s can be written", path)
			}

			continue
		}

		if !info.Mode().IsRegular() {
			return errors.Errorf("read_only: %s is neither a file nor a directory", path)
		}

		// Opening for writing changes nothing by itself.
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_ = f.Close()
			return errors.Errorf("read_only: %s can be written", path)
		}
	}

	return nil
}

func createProbeFile(dir string) (string, error) {
	f, err := os.CreateTemp(dir, ".lightness-probe-")
	if err != nil {
		return "", errors.WithStack(err)
	}

	return f.Name(), errors.WithStack(f.Close())
}

// verifyIsolation checks, from inside, what the probe was meant to apply.
func verifyIsolation(spec launchSpec, abi int) error {
	var rlim unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_AS, &rlim); err != nil || rlim.Max != spec.MemoryBytes {
		return errors.New("the memory limit is not in place")
	}
	if err := unix.Getrlimit(unix.RLIMIT_NPROC, &rlim); err != nil || rlim.Max != spec.MaxProcesses {
		return errors.New("the process limit is not in place")
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return errors.Wrap(err, "list network interfaces")
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback == 0 {
			return errors.Errorf("the network namespace has the interface %s", iface.Name)
		}
	}

	conn, err := net.DialTimeout("tcp", "192.0.2.1:80", time.Second)
	if err == nil {
		_ = conn.Close()
		return errors.New("an outgoing connection succeeded")
	}

	if fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM, 0); err == nil {
		_ = unix.Close(fd)
		return errors.New("the seccomp filter lets a datagram Unix socket be created")
	}
	if conn, err := net.Dial("unix", "/nonexistent-lightness-probe.sock"); err == nil || !errors.Is(err, unix.EPERM) {
		if conn != nil {
			_ = conn.Close()
		}
		return errors.New("the seccomp filter does not deny connect")
	}

	if wd, err := os.Getwd(); err != nil || wd != spec.WorkDir {
		return errors.New("the working directory is not the ephemeral one")
	}

	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMPDIR=") {
			return errors.New("the environment was not emptied")
		}
	}

	if abi > 0 {
		if _, err := os.ReadDir("/"); err == nil {
			return errors.New("Landlock is available but the root directory is still readable")
		}
	}

	return nil
}

// binaryPath is the path the checksum is computed on: the open descriptor
// itself, so that the bytes checked are the bytes the launcher runs.
func binaryPath(f *os.File) string {
	return fmt.Sprintf("/proc/self/fd/%d", f.Fd())
}
