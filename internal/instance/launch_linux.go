package instance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// A kernel-held lease prevents two users from claiming the same slot or
// advanced table concurrently, including during startup before links exist.
func Lease(name string) (*os.File, error) {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: "@aviary-" + name}); err != nil {
		syscall.Close(fd)
		return nil, fmt.Errorf("Aviary %s is already reserved or unavailable: %w", name, err)
	}
	return os.NewFile(uintptr(fd), name), nil
}

func SlotLease(slot int) (*os.File, error) { return Lease("slot-" + strconv.Itoa(slot)) }

func GuardInterface(name string) error {
	links, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Name == name {
			return fmt.Errorf("interface %s already exists, refusing to reuse it", name)
		}
	}
	return nil
}

type IPQuery func(context.Context, ...string) ([]byte, error)

func GuardTable(ctx context.Context, ip IPQuery) error {
	for _, family := range []string{"-4", "-6"} {
		for _, args := range [][]string{{family, "rule", "show"}, {family, "route", "show", "table", "all"}} {
			raw, err := ip(ctx, append([]string{"-N"}, args...)...)
			if err != nil {
				return err
			}
			var entries []struct {
				Table any `json:"table"`
			}
			if err := json.Unmarshal(raw, &entries); err != nil {
				return err
			}
			for _, row := range entries {
				switch fmt.Sprint(row.Table) {
				case "7120", "netbird":
					return errors.New("NetBird table 7120 already in use. Refusing to start another advanced session")
				}
			}
		}
	}
	return nil
}

// RunDaemon enforces the same startup guards for every service manager.
// prepare runs only after all inspections, immediately before exec.
func (store Store) RunDaemon(ctx context.Context, c Config, ip IPQuery, prepare func() error) error {
	lock, err := store.LockInstance(c)
	if err != nil {
		return err
	}
	defer lock.Close()
	slot, err := SlotLease(c.Slot)
	if err != nil {
		return err
	}
	defer slot.Close()
	var table *os.File
	if !c.Legacy {
		table, err = Lease("routing-table-7120")
		if err != nil {
			return err
		}
		defer table.Close()
	}
	if err := GuardInterface(c.Interface()); err != nil {
		return err
	}
	if !c.Legacy {
		if err := GuardTable(ctx, ip); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return store.execDaemon(c, prepare, lock, slot, table)
}
