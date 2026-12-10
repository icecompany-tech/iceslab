package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func coreBinary(env, name string) string {
	if v, ok := os.LookupEnv(env); ok {
		return v
	}
	for _, dir := range []string{"/usr/local/bin", "/usr/bin"} {
		p := filepath.Join(dir, name)
		if _, e := os.Stat(p); e == nil {
			return p
		}
	}
	return ""
}

type limitedOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (s *limitedOutput) Write(p []byte) (int, error) {
	const limit = 1 << 20
	n := len(p)
	room := limit - s.buf.Len()
	if n > room {
		s.overflow = true
		p = p[:room]
	}
	_, _ = s.buf.Write(p)
	return n, nil
}
func checkCore(ctx context.Context, typ string, configs []json.RawMessage) (sampleCheck, bool, error) {
	key, name, verb := "XRAY_BIN", "xray", "-test"
	if typ == "singbox" {
		key, name, verb = "SINGBOX_BIN", "sing-box", "check"
	}
	bin := coreBinary(key, name)
	if bin == "" {
		return sampleCheck{Message: "not checked: no " + name + " binary on the panel"}, false, nil
	}
	if len(configs) == 0 {
		return sampleCheck{Message: "not checked: no configurations were rendered"}, false, nil
	}
	dir, e := os.MkdirTemp("", "iceslab-dry-")
	if e != nil {
		return sampleCheck{}, false, errors.New("create temporary template check directory")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for i, c := range configs {
		p := filepath.Join(dir, fmt.Sprintf("config-%d.json", i))
		if e = os.WriteFile(p, c, 0600); e != nil {
			return sampleCheck{}, false, errors.New("write temporary template config")
		}
		run, stop := context.WithTimeout(ctx, 15*time.Second)
		cmd := exec.CommandContext(run, bin, verb, "-c", p)
		cmd.WaitDelay = time.Second
		var stdout, stderr limitedOutput
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		e = cmd.Run()
		stopped := run.Err() != nil
		stop()
		if e == nil && !stdout.overflow && !stderr.overflow {
			continue
		}
		var status *exec.ExitError
		if stopped || stdout.overflow || stderr.overflow || !errors.As(e, &status) || status.ExitCode() < 0 {
			return sampleCheck{Message: "not checked: " + name + " did not complete the check"}, true, nil
		}
		msg := strings.TrimSpace(stderr.buf.String() + stdout.buf.String())
		if msg == "" {
			msg = e.Error()
		}
		if len(configs) > 1 {
			msg = fmt.Sprintf("element %d: %s", i+1, msg)
		}
		return sampleCheck{new(false), msg}, false, nil
	}
	return sampleCheck{OK: new(true)}, false, nil
}
