package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
)

const greSingBoxVersion = "sing-box version 1.13.14"

// DetectGREStartup opts in only when the deployment supplies a private state
// directory and the local program and kernel checks succeed.
func DetectGREStartup(ctx context.Context, stateDir, binary string) (*GREStartup, error) {
	if stateDir == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := checkGREStartup(ctx, stateDir, binary, chain.CheckGREKernel, exec.LookPath, greRunStartupCheck); err != nil {
		return nil, err
	}
	return &GREStartup{StateDir: stateDir, Authority: NewGREProofAuthority(), compatible: true,
		multiProtocol: checkGREMultiProtocol(ctx, binary, greRunStartupCheck)}, nil
}

func checkGREStartup(ctx context.Context, stateDir, binary string, kernel func(context.Context) error, lookPath func(string) (string, error), run func(context.Context, string, string, ...string) ([]byte, error)) error {
	if !filepath.IsAbs(stateDir) || !filepath.IsAbs(binary) {
		return fmt.Errorf("GRE requires absolute state and sing-box paths")
	}
	fi, err := os.Lstat(binary)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("GRE requires a regular protected sing-box executable")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
		return fmt.Errorf("GRE requires a trusted sing-box executable owner")
	}
	for _, tool := range []string{"ip", "nft", "ping"} {
		if _, err := lookPath(tool); err != nil {
			return fmt.Errorf("GRE tool %s is unavailable: %w", tool, err)
		}
	}
	version, err := run(ctx, binary, "", "version")
	line, _, _ := strings.Cut(string(version), "\n")
	if err != nil || strings.TrimSpace(line) != greSingBoxVersion {
		return fmt.Errorf("GRE requires the checked sing-box 1.13.14 profile")
	}
	const config = `{"inbounds":[{"type":"shadowsocks","tag":"gre-in","listen":"172.23.197.1","listen_port":27003,"method":"2022-blake3-aes-256-gcm","password":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","users":[{"name":"check","password":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}]}],"outbounds":[{"type":"shadowsocks","tag":"gre-check","server":"172.23.197.2","server_port":27003,"bind_interface":"gre-l4095","inet4_bind_address":"172.23.197.1","method":"2022-blake3-aes-256-gcm","password":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}],"route":{"final":"gre-check"}}`
	if _, err := run(ctx, binary, config, "check", "-c", "/dev/stdin"); err != nil {
		return fmt.Errorf("sing-box rejected the GRE SS2022 profile: %w", err)
	}
	return kernel(ctx)
}

func greRunStartupCheck(ctx context.Context, binary, input string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdin = strings.NewReader(input)
	return cmd.Output()
}
