package ui

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNoServiceActivation(t *testing.T) {
	// Keep the real user bus unreachable even if the guard regresses.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+t.TempDir()+"/missing")
	for _, dest := range []string{uiBusName, "org.example.UI", ":1.2 service", "", ":1.0\n"} {
		_, err := sessionBus(context.Background(), dest, uiBusPath, uiBusName+".SendMessage", "'{}'")
		if err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Fatalf("destination %q not rejected before dispatch: %v", dest, err)
		}
	}
}

func TestRequireVacant(t *testing.T) {
	for _, tc := range []struct {
		reply string
		err   error
		want  bool
	}{
		{"(false,)", nil, true},
		{"(true,)", nil, false},
		{"false", nil, false},
		{"('false',)", nil, false},
		{"", errors.New("no session bus"), false},
	} {
		call := busCall(func(_ context.Context, dest, path, method, arg string) (string, error) {
			if dest != busDriver || path != busPath || method != busDriver+".NameHasOwner" || arg != uiBusName {
				t.Fatal(dest, path, method, arg)
			}
			return tc.reply, tc.err
		})
		if err := call.requireVacant(context.Background()); (err == nil) != tc.want {
			t.Errorf("reply %q: %v", tc.reply, err)
		}
	}
}

func TestPresentTargetsOnlyVerifiedConnection(t *testing.T) {
	const owner, pid = "(':1.745',)", "(uint32 543,)"
	broken := errors.New("simulated bus failure")
	for _, tc := range []struct {
		label, nameReply, pidReply, sendReply string
		verifyErr, sendErr                    error
		wantCalls                             int
	}{
		{"matched", owner, pid, "()", nil, nil, 3},
		{"nonunique", "('io.netbird.ui.SingleInstance',)", pid, "()", nil, nil, 1},
		{"malformed", "(':1.745',) extra", pid, "()", nil, nil, 1},
		{"bare name", ":1.745", pid, "()", nil, nil, 1},
		{"other process", owner, "(uint32 5430,)", "()", nil, nil, 2},
		{"bad signature", owner, "('543',)", "()", nil, nil, 2},
		{"changed identity", owner, pid, "()", broken, nil, 2},
		{"endpoint missing", owner, pid, "", nil, broken, 3},
		{"unexpected return type", owner, pid, "(true,)", nil, nil, 3},
	} {
		t.Run(tc.label, func(t *testing.T) {
			var calls [][]string
			verified := false
			call := busCall(func(_ context.Context, dest, path, method, arg string) (string, error) {
				calls = append(calls, []string{dest, path, method, arg})
				switch len(calls) {
				case 1:
					return tc.nameReply, nil
				case 2:
					return tc.pidReply, nil
				case 3:
					if !verified {
						t.Fatal("sent message without rechecking the process")
					}
					return tc.sendReply, tc.sendErr
				default:
					t.Fatal("unexpected fallback")
				}
				return "", nil
			})
			err := call.present(context.Background(), 543, func() error { verified = true; return tc.verifyErr })
			if (err == nil) != (tc.label == "matched") {
				t.Fatalf("unexpected result: %v", err)
			}
			want := [][]string{
				{busDriver, busPath, busDriver + ".GetNameOwner", uiBusName},
				{busDriver, busPath, busDriver + ".GetConnectionUnixProcessID", ":1.745"},
				{":1.745", "/io/netbird/ui/SingleInstance", "io.netbird.ui.SingleInstance.SendMessage", "'{}'"},
			}
			if !reflect.DeepEqual(calls, want[:tc.wantCalls]) {
				t.Errorf("unexpected calls: %v", calls)
			}
		})
	}
}
