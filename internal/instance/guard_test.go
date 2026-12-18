package instance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOldUnitCompatibility(t *testing.T) {
	s := testStore(t)
	c, err := s.Plan("work", "https://example.org", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Add(c); err != nil {
		t.Fatal(err)
	}
	oldUnit := s.oldUnitText(c, "")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(s.unitFile(c), []byte(oldUnit))
	if err := s.Migrate(c); err == nil {
		t.Fatal("accepted new advanced unit with preflight removed")
	}
	oldMetadata, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(s.State(c), "instance.json"), oldMetadata)
	if err := s.CheckUnit(c); !errors.Is(err, ErrOldUnit) {
		t.Fatal(err)
	}
	if err := s.Migrate(c); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckUnit(c); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.UnitText(c), "RestartPreventExitStatus=78") {
		t.Fatal(s.UnitText(c))
	}
	write(s.unitFile(c), []byte(oldUnit+"# changed\n"))
	if err := s.Migrate(c); err == nil {
		t.Fatal("accepted changed previous unit")
	}
}

func TestGuardedMigration(t *testing.T) {
	s := testStore(t)
	for _, legacy := range []bool{false, true} {
		name, condition := "lab", "ExecCondition=:/usr/bin/sh -c "+quote(tableGuard)+"\n"
		if legacy {
			name, condition = "studio", ""
		}
		c, err := s.Plan(name, "https://example.org", legacy)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Add(c); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(s.unitFile(c), []byte(s.oldUnitText(c, condition)), 0600); err != nil {
			t.Fatal(err)
		}
		if err = s.Migrate(c); err != nil {
			t.Fatal(err)
		}
		if err = s.CheckUnit(c); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExternalService(t *testing.T) {
	s := testStore(t)
	c, err := s.Plan("lab", "https://example.org", true)
	if err != nil {
		t.Fatal(err)
	}
	c.External = true
	if err = s.Add(c); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(s.UnitDir); !os.IsNotExist(err) {
		t.Fatal("created systemd directory")
	}
	env := s.DaemonEnv(c, []string{"HOME=/home/user", "NB_SETUP_KEY=bad", "NB_USE_LEGACY_ROUTING=false", "WT_CONFIG=bad", "LISTEN_FDS=bad"})
	if len(env) != 7 || strings.Contains(strings.Join(env, " "), "bad") {
		t.Fatal(env)
	}
	for _, want := range []string{"HOME=/home/user", "NB_USE_LEGACY_ROUTING=true", "NB_STATE_DIR=" + s.State(c), "NB_NFTABLES_TABLE=aviary_1", "NB_FWMARK_BASE=0x20100"} {
		if !slices.Contains(env, want) {
			t.Fatal(env)
		}
	}
	lock, err := s.LockInstance(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Archive(c); err == nil {
		t.Fatal("removed live registration")
	}
	if err = lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Archive(c); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateRelocatedBuild(t *testing.T) {
	s := testStore(t)
	c, err := s.Plan("lab", "https://example.org", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Add(c); err != nil {
		t.Fatal(err)
	}
	old := s.unitForBinary(c, "/tmp/build 100%/aviary")
	for _, changed := range []string{
		old + "# customized\n",
		strings.Replace(old, " service run lab", " service run different", 1),
		strings.Replace(old, "/aviary\" service", "/other\" service", 1),
		strings.Replace(old, "RestartPreventExitStatus=78\n", "", 1),
	} {
		if err = os.WriteFile(s.unitFile(c), []byte(changed), 0600); err != nil {
			t.Fatal(err)
		}
		if err = s.Migrate(c); err == nil {
			t.Fatal("accepted unrelated unit change")
		}
	}
	if err = os.WriteFile(s.unitFile(c), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.CheckUnit(c); !errors.Is(err, ErrOldUnit) {
		t.Fatal(err)
	}
	if err = s.Migrate(c); err != nil {
		t.Fatal(err)
	}
	if err = s.CheckUnit(c); err != nil {
		t.Fatal(err)
	}
}
