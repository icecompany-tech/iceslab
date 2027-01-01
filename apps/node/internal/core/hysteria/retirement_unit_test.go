package hysteria

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestRetirementChecksLoadedUnit(t *testing.T) {
	const path = "/run/iceslab-hysteria/config.yaml"
	const unit = "[Unit]\nAfter=network-online.target iceslab-node.service\nBindsTo=iceslab-node.service\nConditionPathExists=" + path + "\n[Service]\nExecStart=/usr/local/bin/hysteria server -c " + path + "\n"
	const stopped = "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=no\n"
	const runtime = "RuntimeDirectory=iceslab-hysteria\nRuntimeDirectoryPreserve=no\nNeedDaemonReload=no\n"
	for _, tc := range []struct {
		name, env, fragment, state, owner string
		want                              bool
	}{
		{"matching", path, unit, stopped, runtime, true},
		{"legacy_env", "/etc/hysteria/config.yaml", unit, stopped, runtime, false},
		{"legacy_unit", path, strings.ReplaceAll(unit, path, "/etc/hysteria/config.yaml"), stopped, runtime, false},
		{"wrong_command", path, strings.Replace(unit, "-c "+path, "-c /etc/hysteria/config.yaml", 1), stopped, runtime, false},
		{"override", path, unit + "[Service]\nExecStart=\nExecStart=/bin/false\n", stopped, runtime, false},
		{"different_condition", path, strings.Replace(unit, "Exists="+path, "Exists=/tmp/other", 1), stopped, runtime, false},
		{"unbound", path, strings.Replace(unit, "BindsTo=", "#BindsTo=", 1), stopped, runtime, false},
		{"running", path, unit, strings.Replace(stopped, "inactive", "active", 1), runtime, false},
		{"stale", path, unit, strings.Replace(stopped, "=no", "=yes", 1), runtime, false},
		{"preserved", path, unit, stopped, strings.Replace(runtime, "=no", "=yes", 1), false},
		{"no_runtime", path, unit, stopped, "", false},
		{"no_reply", path, "", stopped, runtime, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(Config{ConfigPath: tc.env, ServiceUnit: "hysteria", CmdOutput: func(_ context.Context, cmd string, args ...string) ([]byte, error) {
				if cmd != "systemctl" || len(args) < 2 {
					t.Fatal("unexpected command")
				}
				switch {
				case args[0] == "cat" && args[len(args)-1] == "hysteria.service" && tc.fragment != "":
					return []byte(tc.fragment), nil
				case args[0] == "show" && args[len(args)-1] == "hysteria.service":
					return []byte(tc.state), nil
				case args[0] == "show" && args[len(args)-1] == "iceslab-node.service":
					return []byte(tc.owner), nil
				default:
					return nil, errors.New("unavailable")
				}
			}}, slog.New(slog.DiscardHandler))
			a.idled = true
			verification, ok := any(a).(interface{ RetirementConfirmed(context.Context) bool })
			if !ok || verification.RetirementConfirmed(t.Context()) != tc.want {
				t.Fatal("incorrect loaded unit attestation")
			}
		})
	}
}
