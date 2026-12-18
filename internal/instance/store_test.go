package instance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testStore(t *testing.T) Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "avi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := Store{Root: filepath.Join(dir, "a space%u", "aviary"), UnitDir: filepath.Join(dir, "units")}
	l, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return s
}

func TestLifecycle(t *testing.T) {
	s := testStore(t)
	if l, e := s.Lock(); e == nil {
		l.Close()
		t.Fatal("double lock allowed")
	}
	const server = "https://nb.example.org:443"
	w, err := s.Plan("work", server, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Add(w); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Plan("home", server, false); err == nil {
		t.Fatal("shared table allowed")
	}
	h, err := s.Plan("home", server, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Add(h); err != nil {
		t.Fatal(err)
	}
	if w.Interface() == h.Interface() || w.Port() == h.Port() || s.Address(w) == s.Address(h) || w.Profile() == h.Profile() {
		t.Fatal("duplicate instance settings")
	}
	for _, c := range []Config{w, h} {
		if err = s.CheckUnit(c); err != nil {
			t.Fatal(err)
		}
		u := s.UnitText(c)
		if strings.Contains(u, "XDG_CONFIG_HOME") || !strings.Contains(u, "a space%%u") || !strings.Contains(u, " service run "+c.Name) || strings.Contains(u, "NB_") {
			t.Fatal(u)
		}
		for _, fn := range []string{"default.json", "instance.json"} {
			st, e := os.Stat(filepath.Join(s.State(c), fn))
			if e != nil || st.Mode().Perm() != 0600 {
				t.Fatal("incorrect permissions", e)
			}
		}
	}
	saved, err := s.Archive(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(saved, "default.json")); err != nil {
		t.Fatal(err)
	}
	out, err := s.List()
	if err != nil || len(out) != 1 || out[0] != w {
		t.Fatal(out, err)
	}
	if _, err = s.Plan("work", server, true); err == nil {
		t.Fatal("duplicate allowed")
	}
}

func TestBadConfiguration(t *testing.T) {
	s := testStore(t)
	for _, bad := range []string{"", "..", "work/abc", "-option", "\n", "Work", "@w", "a b", strings.Repeat("a", 25)} {
		if _, e := s.Plan(bad, "https://example.org", true); e == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, bad := range []string{"", "https://", "http://server", "https://u:p@server", "https://host?secret=1", "https://x\n[Unit]"} {
		if _, e := s.Plan("office", bad, true); e == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestKeepUnmanagedUnit(t *testing.T) {
	s := testStore(t)
	c, err := s.Plan("home", "https://example.org", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.UnitDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.unitFile(c), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.Add(c) == nil {
		t.Fatal("overwrote unit")
	}
	if _, err = s.Archive(c); err == nil {
		t.Fatal("removed unmanaged unit")
	}
	data, _ := os.ReadFile(s.unitFile(c))
	if string(data) != "preserve" {
		t.Fatal("modified original unit")
	}
	list, err := s.List()
	if err != nil || len(list) > 0 {
		t.Fatal(list, err)
	}
}

func TestExistingRegistrations(t *testing.T) {
	base := testStore(t)
	state := base.Root
	current, err := Open(state, base.UnitDir)
	if err != nil || current.Root != filepath.Join(state, "aviary") {
		t.Fatal(current, err)
	}
	create := func(s Store, name string) {
		t.Helper()
		l, err := s.Lock()
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		c, err := s.Plan(name, "https://example.org", false)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	old := Store{Root: filepath.Join(state, "nbfleet"), UnitDir: base.UnitDir}
	create(old, "work")
	active, err := Open(state, base.UnitDir)
	if err != nil || active != old {
		t.Fatal(active, err)
	}
	all, err := active.List()
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	c := all[0]
	if c.Unit() != "nbfleet-work.service" || c.Profile() != "nbfleet-work" || c.Interface() != "nbf1" || !strings.Contains(strings.Join(active.DaemonEnv(c, nil), " "), "NB_NFTABLES_TABLE=nbfleet_1") {
		t.Fatal(active.UnitText(c))
	}
	if err = active.CheckUnit(c); err != nil {
		t.Fatal(err)
	}
	if _, err = active.Plan("home", "https://example.org", false); err == nil {
		t.Fatal("allowed two advanced instances")
	}
	create(current, "other")
	if _, err = Open(state, base.UnitDir); err == nil {
		t.Fatal("accepted split state")
	}
}
