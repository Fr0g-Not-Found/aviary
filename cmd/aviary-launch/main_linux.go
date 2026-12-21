// aviary-launch is the only file-capability entry point. Build with CGO_ENABLED=0.
// Its entire input is one instance name. The caller cannot select a program,
// a command line, a home directory or an environment for the daemon.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"aviary/internal/instance"
)

func main() {
	// The CLI supplies a close-on-exec error channel. Never leak inherited
	// descriptors into the daemon. RunDaemon separately preserves its locks.
	report := os.Stderr
	var st syscall.Stat_t
	if syscall.Fstat(3, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO {
		report = os.NewFile(3, "startup")
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(report, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 || !instance.ValidName(args[0]) {
		return errors.New("expected one registered Aviary instance name")
	}
	if os.Getuid() == 0 || os.Geteuid() != os.Getuid() || os.Getegid() != os.Getgid() {
		return errors.New("launcher requires a regular user")
	}
	os.Clearenv()
	syscall.Umask(0077)
	if err := os.Chdir("/"); err != nil {
		return err
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, f := range fds {
		if n, e := strconv.Atoi(f.Name()); e == nil && n >= 3 {
			syscall.CloseOnExec(n)
		}
	}
	// File mode is the kernel gate. Refuse a mispackaged or copied helper too.
	group, err := user.LookupGroup("aviary")
	if err != nil {
		return errors.New("missing aviary group")
	}
	var self syscall.Stat_t
	if syscall.Stat("/proc/self/exe", &self) != nil || self.Uid != 0 || self.Gid == 0 ||
		strconv.Itoa(int(self.Gid)) != group.Gid || self.Mode&07777 != 0750 {
		return errors.New("expected root:aviary launcher with mode 0750")
	}
	groups, err := os.Getgroups()
	if err != nil || (os.Getgid() != int(self.Gid) && !slices.Contains(groups, int(self.Gid))) {
		return errors.New("current login must belong to the aviary group")
	}
	var binary syscall.Stat_t
	if syscall.Lstat("/usr/bin/netbird", &binary) != nil || binary.Uid != 0 ||
		binary.Mode&syscall.S_IFMT != syscall.S_IFREG || binary.Mode&06022 != 0 {
		return errors.New("expected a regular root-owned NetBird executable without setid or group/other write access")
	}
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil || !filepath.IsAbs(account.HomeDir) || account.HomeDir == "/" {
		return errors.New("cannot determine local user home")
	}
	home := account.HomeDir
	if err := os.Setenv("HOME", home); err != nil {
		return err
	}
	if err := os.Setenv("PATH", "/usr/sbin:/usr/bin:/sbin:/bin"); err != nil {
		return err
	}
	store, err := instance.Open(filepath.Join(home, ".local/state"), filepath.Join(home, ".config/systemd/user"))
	if err != nil {
		return err
	}
	all, err := store.List()
	if err != nil {
		return err
	}
	for _, c := range all {
		if c.Name != args[0] {
			continue
		}
		if !c.Launcher {
			return errors.New("instance is not registered for the launcher")
		}
		var registration syscall.Stat_t
		if syscall.Lstat(filepath.Join(store.State(c), "instance.json"), &registration) != nil ||
			registration.Mode&syscall.S_IFMT != syscall.S_IFREG || registration.Uid != uint32(os.Getuid()) || registration.Mode&0077 != 0 {
			return errors.New("expected a private, user-owned registration")
		}
		return store.RunDaemon(context.Background(), c, lookup, prepare)
	}
	return errors.New("unknown Aviary instance")
}

// File capabilities are not inherited by ip. Ambient grants are set only
// on the thread that replaces this process with the fixed NetBird command.
func lookup(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/ip", append([]string{"-j"}, args...)...).Output()
}

func prepare() error {
	runtime.LockOSThread()
	const (
		version3   = 0x20080522
		noNewPrivs = 38
		ambient    = 47
		raise      = 2
		mask       = 1<<10 | 1<<12 | 1<<13 // NET_BIND_SERVICE, NET_ADMIN, NET_RAW
	)
	header := [2]uint32{version3, 0}
	type caps struct{ effective, permitted, inheritable uint32 }
	var data [2]caps
	if _, _, e := syscall.Syscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)), 0); e != 0 {
		return e
	}
	if data[0].permitted != mask || data[1].permitted != 0 {
		return errors.New("launcher needs exactly CAP_NET_BIND_SERVICE, CAP_NET_ADMIN and CAP_NET_RAW. Check package permissions and nosuid")
	}
	data = [2]caps{{mask, mask, mask}, {}}
	if _, _, e := syscall.Syscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)), 0); e != 0 {
		return e
	}
	if _, _, e := syscall.Syscall6(syscall.SYS_PRCTL, noNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		return e
	}
	for _, bit := range []uintptr{10, 12, 13} {
		if _, _, e := syscall.Syscall6(syscall.SYS_PRCTL, ambient, raise, bit, 0, 0, 0); e != 0 {
			return e
		}
	}
	return nil
}
