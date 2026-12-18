package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sandbox(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("", "nb-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	t.Setenv("PATH", base)
	oldIP, oldCtl := ipBinary, systemctlBinary
	ipBinary, systemctlBinary = filepath.Join(base, "ip"), filepath.Join(base, "systemctl")
	t.Cleanup(func() { ipBinary, systemctlBinary = oldIP, oldCtl })
	return base
}

func addLegacy(t *testing.T, name string, legacy bool) {
	t.Helper()
	store, err := paths()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := store.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	c, err := store.Plan(name, "https://example.org", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Add(c); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyServiceLifecycle(t *testing.T) {
	base := sandbox(t)
	script := `#!/bin/sh
echo "$@" >> "$XDG_CONFIG_HOME/invocations"
if [ "$2" = "show" ]; then
 echo "FragmentPath=$XDG_CONFIG_HOME/systemd/user/$4"
 echo "DropInPaths="
fi
`
	if err := os.WriteFile(filepath.Join(base, "systemctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	call := func(args ...string) {
		t.Helper()
		if err := run(context.Background(), args); err != nil {
			t.Fatal(err)
		}
	}
	call("add", "--dry-run", "--external", "home")
	if _, err := os.Stat(os.Getenv("XDG_STATE_HOME")); !os.IsNotExist(err) {
		t.Fatal("dry run wrote files")
	}
	addLegacy(t, "home", true)
	addLegacy(t, "work", false)
	call("list", "--json")
	call("enable", "home")
	call("stop", "home")
	call("remove", "home")
	b, e := os.ReadFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "invocations"))
	if e != nil || !strings.Contains(string(b), "--user disable --now aviary-home.service") || strings.Contains(string(b), "work.service") {
		t.Fatalf("unexpected commands %q %v", b, e)
	}
}

func TestRejectControlOfObservedSocket(t *testing.T) {
	sandbox(t)
	for _, args := range [][]string{{"up", "--observe", "x=/tmp/foreign.sock"}, {"remove", "../work"}, {"down", "--observe"}, {"add", "--management-url", "https://user@bad.example", "work"}, {"ui", "--observe", "work=/tmp/foreign.sock"}} {
		if err := run(context.Background(), args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestGuardExternalTable(t *testing.T) {
	base := sandbox(t)
	for _, table := range []string{"7120", `"netbird"`, `"7120"`, `"main"`} {
		script := "#!/bin/sh\necho '[{\"table\":" + table + "}]'\n"
		if err := os.WriteFile(filepath.Join(base, "ip"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		err := guardTable(context.Background())
		if (err == nil) != (table == `"main"`) {
			t.Fatal(table, err)
		}
	}
}

func TestExternalWithoutSystemd(t *testing.T) {
	sandbox(t)
	ctx := context.Background()
	if err := run(ctx, []string{"add", "--external", "lab"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"enable", "lab"}, {"stop", "lab"}, {"service", "migrate", "lab"}, {"service", "run", "missing"}, {"service", "run", "../lab"}} {
		if err := run(ctx, args); err == nil || strings.Contains(err.Error(), "systemctl") {
			t.Fatal(args, err)
		}
	}
	if err := run(ctx, []string{"remove", "lab"}); err != nil {
		t.Fatal(err)
	}
}

func TestTableChecksBothFamilies(t *testing.T) {
	base := sandbox(t)
	for _, match := range []string{"-4 rule", "-4 route", "-6 rule", "-6 route"} {
		for _, reply := range []string{"echo '[{\"table\":7120}]'", "exit 1", "echo bad"} {
			script := "#!/bin/sh\ncase \"$*\" in *\"-N " + match + "\"*) " + reply + ";; *) echo '[]';; esac\n"
			if err := os.WriteFile(filepath.Join(base, "ip"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := guardTable(context.Background()); err == nil {
				t.Fatal(match, reply)
			}
		}
	}
}

func TestRefuseServiceOverrides(t *testing.T) {
	base := sandbox(t)
	ctx := context.Background()
	addLegacy(t, "lab", false)
	for _, output := range []string{"FragmentPath=/tmp/other.service\nDropInPaths=", "FragmentPath=$XDG_CONFIG_HOME/systemd/user/aviary-lab.service\nDropInPaths=/etc/override", "DropInPaths="} {
		script := "#!/bin/sh\nif [ \"$2\" = show ]; then echo \"" + output + "\"; fi\n"
		if err := os.WriteFile(filepath.Join(base, "systemctl"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		if err := run(ctx, []string{"enable", "lab"}); err == nil || !strings.Contains(err.Error(), "override") {
			t.Fatal(output, err)
		}
	}
}
