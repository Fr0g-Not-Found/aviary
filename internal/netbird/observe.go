package netbird

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Observe creates a read-only client. Observing a socket does not establish
// where the other daemon stores its state (often the socket is under /run).
func Observe(path string) (Client, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "?#%") || TextField(path) != path {
		return Client{}, errors.New("expected an absolute Unix socket path without URI delimiters or control characters")
	}
	path = canonicalSocketPath(path)
	if err := checkObservedSocket(path); err != nil {
		return Client{}, err
	}
	return Client{Binary: "/usr/bin/netbird", Address: "unix://" + path, observed: true}, nil
}

// Normalize the standard /var/run alias to its fixed destination.
// Resolving arbitrary links would skip validation of their ancestors.
func canonicalSocketPath(path string) string {
	if strings.HasPrefix(path, "/var/run/") {
		if dir, err := filepath.EvalSymlinks("/var/run"); err == nil && dir == "/run" {
			return strings.TrimPrefix(path, "/var")
		}
	}
	return path
}

func checkObservedSocket(path string) error {
	if strings.ContainsAny(path, "?#%") || TextField(path) != path {
		return errors.New("invalid observed socket path")
	}
	dir := filepath.Dir(path)
	if err := checkAncestors(dir); err != nil {
		return err
	}
	parent, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	sock, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if sock.Mode()&os.ModeSocket == 0 {
		return errors.New("expected a Unix socket")
	}
	owner := sock.Sys().(*syscall.Stat_t).Uid
	dirOwner := parent.Sys().(*syscall.Stat_t).Uid
	if err := checkSocketOwners(uint32(os.Getuid()), owner, dirOwner, parent.Mode()); err != nil {
		return err
	}
	// Socket write permissions allow clients to connect; they never let
	// another user replace the listener. NetBird normally creates 0666
	// sockets. Check the directory protecting its name and actual access.
	if err := syscall.Access(path, 2); err != nil {
		return fmt.Errorf("observed socket is not accessible: %w", err)
	}
	return nil
}

func checkSocketOwners(uid, owner, dirOwner uint32, dirMode os.FileMode) error {
	if owner != uid && owner != 0 {
		return errors.New("observed socket must belong to the current user or root")
	}
	if !dirMode.IsDir() || (dirOwner != uid && dirOwner != 0) || dirMode.Perm()&0022 != 0 {
		return errors.New("observed socket needs a directory owned by the current user or root with no group or other write access")
	}
	return nil
}

// Visit every directory above the socket's immediate parent, top down.
// In a trusted sticky directory only the owner of the next entry, the
// directory owner or root can replace it. We check that next owner too.
// The immediate parent has the stricter permissions in checkSocketOwners.
func checkAncestors(dir string) error {
	root, err := os.Lstat("/")
	if err != nil {
		return err
	}
	if root.Mode().Perm()&0022 != 0 {
		return errors.New("untrusted writable filesystem root")
	}
	uid := uint32(os.Getuid())
	path := "/"
	for _, part := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
		path = filepath.Join(path, part)
		if path == dir {
			break
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		mode := info.Mode()
		owner := info.Sys().(*syscall.Stat_t).Uid
		trusted := owner == 0 || owner == uid
		if !trusted && path == "/tmp" && mode&os.ModeSticky != 0 {
			// A user namespace can report host root as the overflow UID.
			// Only accept that mapping for the system's sticky /tmp;
			// never treat overflow as root for arbitrary paths.
			trusted = owner == root.Sys().(*syscall.Stat_t).Uid
		}
		if !trusted || !mode.IsDir() || mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0 {
			return fmt.Errorf("untrusted observed socket ancestor %q", path)
		}
	}
	return nil
}
