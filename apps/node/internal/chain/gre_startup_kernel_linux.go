package chain

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// CheckGREKernel exercises the packet-fence syntax in nft check mode. It
// neither loads a module nor commits a transaction to the network namespace.
func CheckGREKernel(ctx context.Context) error {
	if err := greNetAdmin(); err != nil {
		return err
	}
	if _, err := os.Stat("/sys/module/ip_gre"); err != nil {
		return fmt.Errorf("IP GRE module is unavailable: %w", err)
	}
	owner, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	name := "iceslab_gre_check_" + strings.ReplaceAll(owner.String(), "-", "")
	gate := GREKernelGate{manager: &GREManager{cfg: GREConfig{Slot: 4095}}, spec: GRESpec{
		InnerLocal: netip.MustParseAddr("172.23.255.253"), InnerPeer: netip.MustParseAddr("172.23.255.254"),
	}}
	permit := fmt.Sprintf("meta time < %q", time.Now().UTC().Add(10*time.Second).Format("2006-01-02 15:04:05"))
	if _, err := runGRENFT(ctx, gate.batch(name, "iceslab-gre-startup-check", false, permit, 5*time.Second), "--check", "-f", "-"); err != nil {
		return fmt.Errorf("kernel GRE packet guard check failed: %w", err)
	}
	return nil
}
