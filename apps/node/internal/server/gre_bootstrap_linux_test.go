package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGREStartupChecksBothSS2022IdentitiesAndKernel(t *testing.T) {
	stateDir := t.TempDir()
	binary := filepath.Join(stateDir, "sing-box")
	if err := os.WriteFile(binary, []byte("synthetic, never executed"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, missingTool, version string
		engineErr, kernelErr       error
	}{
		{name: "compatible", version: greSingBoxVersion},
		{name: "old sing-box", version: "sing-box version 1.13.13"},
		{name: "nft unavailable", version: greSingBoxVersion, missingTool: "nft"},
		{name: "SS2022 rejected", version: greSingBoxVersion, engineErr: errors.New("synthetic engine rejection")},
		{name: "kernel guard unavailable", version: greSingBoxVersion, kernelErr: errors.New("synthetic kernel rejection")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var checks, kernelChecks int
			err := checkGREStartup(t.Context(), stateDir, binary, func(context.Context) error {
				kernelChecks++
				return tc.kernelErr
			}, func(tool string) (string, error) {
				if tool == tc.missingTool {
					return "", os.ErrNotExist
				}
				return "/synthetic/" + tool, nil
			}, func(_ context.Context, executable, input string, args ...string) ([]byte, error) {
				if executable != binary {
					t.Fatal("startup checked a different executable")
				}
				switch strings.Join(args, " ") {
				case "version":
					return []byte(tc.version + "\n"), nil
				case "check -c /dev/stdin":
					checks++
					if !strings.Contains(input, greDrawingServerKey+":"+greDrawingUserKey) ||
						!strings.Contains(input, `"users":[{"name":"check","password":"`+greDrawingUserKey+`"}]`) {
						t.Fatal("startup test config omitted one side of SS2022")
					}
					return nil, tc.engineErr
				default:
					t.Fatal("unexpected startup command")
					return nil, nil
				}
			})
			if (err == nil) != (tc.name == "compatible") {
				t.Fatalf("startup compatibility returned %v", err)
			}
			if checks > 1 || kernelChecks > 1 || tc.name == "compatible" && (checks != 1 || kernelChecks != 1) ||
				(tc.missingTool != "" || tc.version != greSingBoxVersion || tc.engineErr != nil) && kernelChecks != 0 {
				t.Fatalf("unexpected startup checks: engine=%d kernel=%d", checks, kernelChecks)
			}
		})
	}
	if startup, err := DetectGREStartup(t.Context(), "", ""); startup != nil || err != nil {
		t.Fatalf("legacy startup should skip GRE checks: %v", err)
	}
}
