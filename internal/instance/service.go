package instance

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// LockInstance is separate from the lifecycle lock. The caller of systemctl
// may hold that lock while the foreground service is starting.
func (s Store) LockInstance(c Config) (*os.File, error) {
	if err := s.validate(c); err != nil {
		return nil, err
	}
	dir := s.State(c)
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("%s already running or locked: %w", c.Name, err)
	}
	// A concurrent archive can move the directory between List and flock.
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	current, err := os.Lstat(dir)
	if err != nil || !os.SameFile(st, current) {
		return nil, errors.New("instance directory changed")
	}
	// Older daemons do not hold a lock. A stale socket is safe for NetBird
	// to handle after a crash, but a live or inaccessible socket is not.
	socket := filepath.Join(dir, "daemon.sock")
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("unexpected daemon socket file")
		}
		conn, dialErr := net.DialTimeout("unix", socket, time.Second)
		if dialErr == nil {
			conn.Close()
			return nil, fmt.Errorf("%s already running", c.Name)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ok = true
	return f, nil
}

func (s Store) DaemonEnv(c Config, inherited []string) []string {
	var env []string
	for _, item := range inherited {
		if !strings.HasPrefix(item, "NB_") && !strings.HasPrefix(item, "WT_") && !strings.HasPrefix(item, "LISTEN_") {
			env = append(env, item)
		}
	}
	return append(env,
		"NB_STATE_DIR="+s.State(c),
		fmt.Sprintf("NB_USE_LEGACY_ROUTING=%t", c.Legacy),
		fmt.Sprintf("NB_NFTABLES_TABLE=%s_%d", c.prefix(), c.Slot),
		fmt.Sprintf("NB_FWMARK_BASE=0x%x", 0x20000+c.Slot*256),
		"NB_DISABLE_SSH_CONFIG=true",
		"NB_UNCLEAN_SHUTDOWN_RESOLV_FILE="+filepath.Join(s.State(c), "resolv.conf"))
}

func (s Store) DaemonArgs(c Config) []string {
	return []string{"/usr/bin/netbird", "service", "run", "--config", filepath.Join(s.State(c), "default.json"), "--daemon-addr", s.Address(c), "--log-file", "console"}
}

// execDaemon hands the launcher's PID and signals directly to NetBird.
func (s Store) execDaemon(c Config, prepare func() error, locks ...*os.File) error {
	config := filepath.Join(s.State(c), "default.json")
	st, err := os.Lstat(config)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("expected a private NetBird default configuration")
	}
	args := s.DaemonArgs(c)
	env := s.DaemonEnv(c, os.Environ())
	// Preserve the advisory directory lock across exec, until NetBird exits.
	for _, lock := range locks {
		if lock == nil {
			continue
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, lock.Fd(), syscall.F_SETFD, 0); errno != 0 {
			return errno
		}
	}
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	if prepare != nil {
		if err := prepare(); err != nil {
			return err
		}
	}
	return syscall.Exec(args[0], args, env)
}
