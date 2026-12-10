//go:build linux

package coreinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

// Files consulted as release policy and scripts run by the installer must belong
// to the host administrator. Never use the agent environment or its source checkout.
func owned(path string, directory bool) bool {
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() != directory || (!directory && !info.Mode().IsRegular()) {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && info.Mode().Perm()&0022 == 0
}

func fileBytes(path string, limit int64) ([]byte, error) {
	if !owned(path, false) {
		return nil, errors.New("untrusted file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("unreadable file")
	}
	return data, nil
}

// A child executes only one of the compiled, local entry points. Inputs are
// typed and the environment is rebuilt; user shell startup files, SSH agents,
// proxy overrides and NODE_PAYLOAD are never forwarded.
func child(ctx context.Context, env []string, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = append([]string{"PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=" + State + "/home", "DEBIAN_FRONTEND=noninteractive", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}, env...)
	cmd.Dir = State
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

type cappedOutput struct{ buf bytes.Buffer }

func (b *cappedOutput) Write(p []byte) (int, error) {
	count := len(p)
	if b.buf.Len()+count > 8192 {
		return 0, errors.New("version output too large")
	}
	return b.buf.Write(p)
}

func probe(ctx context.Context, env []string, program string, args ...string) (string, bool) {
	query, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := child(query, env, program, args...)
	var output cappedOutput
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return "", false
	}
	return strings.TrimSpace(output.buf.String()), true
}

func approved(ctx context.Context, s Selection) (bool, error) {
	entry := engines[s.Engine]
	script := filepath.Join(Scripts, entry.Script)
	body, err := fileBytes(script, 256<<10)
	if err != nil || !owned(Scripts+"/lib/node-env.sh", false) {
		return false, errors.New("script not provisioned")
	}
	if s.Recipe != nil {
		out, ok := probe(ctx, nil, "/bin/bash", script, "--print-default-recipe")
		var base payload.CoreRecipe
		if !ok || strict([]byte(out), &base) != nil {
			return false, errors.New("no bundled recipe")
		}
		if base == *s.Recipe {
			return true, nil
		}
	} else {
		// These assignments are generated from the shared version manifest
		// into every bundled bootstrap. Read as data without sourcing a script.
		version := regexp.MustCompile(`(?m)^` + entry.Prefix + `_PINNED_VERSION="([^"]+)"$`).FindSubmatch(body)
		digests := regexp.MustCompile(`(?ms)^declare -A ` + entry.Prefix + `_PINNED_SHA256=\(\n([^)]*)^\)$`).FindSubmatch(body)
		if len(version) != 2 || len(digests) != 2 {
			return false, errors.New("no bundled manifest")
		}
		line := []byte("  [" + s.Arch + "]=\"" + s.SHA256 + "\"")
		if string(version[1]) == s.Version && bytes.Contains(append(digests[1], '\n'), append(line, '\n')) {
			return true, nil
		}
	}
	// Optional, local-only list of (engine, arch, version, SHA-256) or complete
	// source recipe identities. Digest equality authorizes the exact bytes.
	path := Policy + "/approved-releases.json"
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	b, err := fileBytes(path, 256<<10)
	if err != nil {
		return false, err
	}
	var choices []Selection
	if strict(b, &choices) != nil {
		return false, errors.New("invalid approval list")
	}
	want, _ := json.Marshal(s)
	for _, choice := range choices {
		test, _ := json.Marshal(choice)
		if bytes.Equal(test, want) {
			return true, nil
		}
	}
	return false, nil
}

// Match a whole version token from the engine's own version line. This also
// distinguishes releases which differ only by a prerelease or build suffix.
func reportsVersion(engine, report, expected string) bool {
	for _, line := range strings.Split(report, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		var got string
		switch engine {
		case "xray":
			if len(fields) >= 2 && fields[0] == "Xray" {
				got = fields[1]
			}
		case "hysteria":
			if len(fields) == 2 && fields[0] == "Version:" {
				got = fields[1]
			}
		case "singbox":
			if len(fields) >= 3 && fields[0] == "sing-box" && fields[1] == "version" {
				got = fields[2]
			}
		case "mtproto":
			got = fields[0]
		case "mieru":
			switch {
			case len(fields) == 1:
				got = fields[0]
			case len(fields) == 2 && fields[0] == "mita":
				got = fields[1]
			case len(fields) == 3 && fields[0] == "mita" && fields[1] == "version":
				got = fields[2]
			}
		}
		if strings.TrimPrefix(got, "v") == expected {
			return true
		}
	}
	return false
}

func execute(ctx context.Context, s Selection, env []string, assetURL string, expiry time.Time) (version, tools, code string) {
	// Coordinate with the operator's normal root installer as well as other
	// jobs. A direct install can be removing/re-enrolling the entire node.
	lock, err := os.OpenFile("/run/iceslab-node-install.lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return "", "", "INSTALLER_UNAVAILABLE"
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return "", "", "NODE_INSTALL_BUSY"
	}
	trusted, err := approved(ctx, s)
	if err != nil {
		return "", "", "INSTALLER_UNAVAILABLE"
	}
	if !trusted && s.Recipe == nil {
		trusted, err = published(ctx, s, assetURL)
		if err != nil {
			if errors.Is(err, errChecksum) {
				return "", "", "CHECKSUM_MISMATCH"
			}
			return "", "", "SOURCE_UNAVAILABLE"
		}
	}
	if !trusted {
		return "", "", "UNTRUSTED_RELEASE"
	}
	if !time.Now().Before(expiry) {
		return "", "", "INSTALL_TICKET_EXPIRED"
	}
	paths := processPaths(s.Engine)
	previous := 0
	if len(paths) > 0 {
		var err error
		previous, _, err = managedProcesses(paths, nil)
		if err != nil {
			return "", "", "INSTALLER_UNAVAILABLE"
		}
	}
	script := filepath.Join(Scripts, engines[s.Engine].Script)
	args := []string{script}
	if s.Engine != "tproxy-server" {
		args = append(args, "--restart-agent")
	}
	deadline, cancel := context.WithTimeout(ctx, 60*time.Minute)
	defer cancel()
	if child(deadline, env, "/bin/bash", args...).Run() != nil {
		return "", "", "INSTALL_FAILED"
	}
	if s.Engine != "tproxy-server" {
		if _, ok := probe(ctx, nil, "/usr/bin/systemctl", "is-active", "--quiet", "iceslab-node.service"); !ok {
			return "", "", "VERSION_NOT_CONFIRMED"
		}
	}
	if s.Recipe != nil {
		out, ok := probe(ctx, env, "/bin/bash", script, "--installed-version")
		if !ok {
			return "", "", "VERSION_NOT_CONFIRMED"
		}
		switch s.Engine {
		case "naive":
			if out == s.Recipe.Caddy && processesConfirmed(ctx, paths, paths[0], previous) {
				return strings.TrimPrefix(out, "v"), "", ""
			}
		case "amneziawg":
			f := strings.Fields(out)
			if len(f) == 2 && f[0] == s.Recipe.ModuleTag && f[1] == s.Recipe.ToolsTag {
				return strings.TrimPrefix(f[0], "v"), strings.TrimPrefix(f[1], "v"), ""
			}
		case "tproxy-server":
			if out == s.Recipe.Commit {
				return out, "", ""
			}
		}
		return "", "", "VERSION_NOT_CONFIRMED"
	}
	var binary, arg string
	switch s.Engine {
	case "xray":
		binary, arg = "/usr/local/bin/xray", "version"
	case "hysteria":
		binary, arg = "/usr/local/bin/hysteria", "version"
	case "singbox":
		binary, arg = "/usr/local/bin/sing-box", "version"
	case "mtproto":
		binary, arg = "/usr/local/bin/mtg", "--version"
	case "mieru":
		name, ok := probe(ctx, nil, "/usr/bin/dpkg-query", "-L", "mita")
		if ok {
			for _, file := range strings.Split(name, "\n") {
				if file == "/usr/bin/mita" || file == "/usr/local/bin/mita" {
					if binary != "" {
						return "", "", "VERSION_NOT_CONFIRMED"
					}
					binary = file
				}
			}
		}
		arg = "version"
	}
	if !owned(binary, false) {
		return "", "", "VERSION_NOT_CONFIRMED"
	}
	out, ok := probe(ctx, nil, binary, arg)
	if !ok || !reportsVersion(s.Engine, out, s.Version) || !processesConfirmed(ctx, paths, binary, previous) {
		return "", "", "VERSION_NOT_CONFIRMED"
	}
	return s.Version, "", ""
}
