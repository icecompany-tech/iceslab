//go:build linux

package coreinstall

import (
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Count only processes in the node's units. An operator running another copy
// of sing-box independently has no connection with the panel's installation.
func managedProcesses(names []string, installed os.FileInfo) (total, current int, err error) {
	proc, err := os.Open("/proc")
	if err != nil {
		return 0, 0, err
	}
	defer proc.Close()
	for {
		batch, readErr := proc.Readdirnames(128)
		for _, pid := range batch {
			if _, err := strconv.Atoi(pid); err != nil {
				continue
			}
			exe := "/proc/" + pid + "/exe"
			p, err := os.Readlink(exe)
			if err != nil {
				continue
			}
			match := false
			for _, name := range names {
				if strings.TrimSuffix(p, " (deleted)") == name {
					match = true
					break
				}
			}
			if !match {
				continue
			}
			group, err := os.ReadFile("/proc/" + pid + "/cgroup")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return 0, 0, err
			}
			ours := false
			for _, line := range strings.Split(string(group), "\n") {
				for _, part := range strings.Split(line, "/") {
					switch part {
					case "iceslab-node.service", "hysteria.service", "mita.service":
						ours = true
					}
				}
			}
			if !ours {
				continue
			}
			total++
			if installed != nil {
				info, err := os.Stat(exe)
				if err == nil && os.SameFile(installed, info) {
					current++
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			return total, current, nil
		}
		if readErr != nil {
			return 0, 0, readErr
		}
	}
}

func processPaths(engine string) []string {
	switch engine {
	case "xray":
		return []string{"/usr/local/bin/xray"}
	case "singbox":
		return []string{"/usr/local/bin/sing-box"}
	case "hysteria":
		return []string{"/usr/local/bin/hysteria"}
	case "mtproto":
		return []string{"/usr/local/bin/mtg"}
	case "mieru":
		return []string{"/usr/bin/mita", "/usr/local/bin/mita"}
	case "naive":
		return []string{"/usr/local/bin/caddy-naive"}
	}
	return nil
}

func processesConfirmed(ctx context.Context, paths []string, binary string, previous int) bool {
	candidate, err := os.Stat(binary)
	if err != nil {
		return false
	}
	query, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		total, matching, err := managedProcesses(paths, candidate)
		if err == nil && total >= previous && matching == total {
			return true
		}
		select {
		case <-query.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}
