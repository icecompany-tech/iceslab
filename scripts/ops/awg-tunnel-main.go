//go:build linux

// Test-only launcher for the private AWG scheduler lab. Build as main.go
// in a disposable module with awg-tunnel.mod and awg-tunnel.sum.
package main

import (
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/amnezia-vpn/amneziawg-go/v3/conn"
	"github.com/amnezia-vpn/amneziawg-go/v3/device"
	"github.com/amnezia-vpn/amneziawg-go/v3/ipc"
	"github.com/amnezia-vpn/amneziawg-go/v3/tun"
)

// The engine samples transport padding before blocking in Read. Do not
// consume even one byte under the pre-configuration offset. Complete that
// iteration with an empty batch and let the engine sample S4 again.
type startupTUN struct {
	tun.Device
	entered chan int
	release chan struct{}
	once    sync.Once
	calls   int // only the engine's single TUN reader touches this field
}

func (d *startupTUN) resume() { d.once.Do(func() { close(d.release) }) }

func (d *startupTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	d.calls++
	switch d.calls {
	case 1:
		d.entered <- offset
		<-d.release
		return 0, nil
	case 2:
		fmt.Printf("first TUN read offset=%d\n", offset)
	}
	return d.Device.Read(bufs, sizes, offset)
}

func isolated(name string) bool {
	server := "awg0"
	if os.Getenv("ICESLAB_E4_AWG3_TUNNEL") == "1" {
		server = "awg3"
	}
	dual := os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1"
	if os.Geteuid() != 0 || os.Getenv("ICESLAB_AWG_ORDERED_LAB") != "1" ||
		(name != server && name != "awga" && name != "awgb" && !(dual && name == "awgc")) {
		return false
	}
	data, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(data))
	if err != nil || len(fields) != 3 || fields[0] != "0" || fields[1] == "0" || fields[2] != "1" {
		return false
	}
	var fs syscall.Statfs_t
	if syscall.Statfs("/run", &fs) != nil || fs.Type != 0x01021994 {
		return false
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	want := map[string]bool{"lo": true}
	if dual {
		// Router starts 1.x first. Each client has only its own outer link.
		if name != server && (name == "awgb") != (server == "awg3") {
			return false
		}
		if name == "awg3" {
			want["awg0"] = true
		}
		if name == "awgc" {
			want["peer2"] = true
		}
	}
	if name == "awga" {
		want["peer0"] = true
	}
	if name == "awgb" {
		want["peer1"] = true
	}
	for _, iface := range interfaces {
		if !want[iface.Name] {
			return false
		}
		delete(want, iface.Name)
	}
	return len(want) == 0
}

func launch(name string) bool {
	if !isolated(name) {
		return false
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	raw, err := tun.CreateTUN(name, device.DefaultMTU)
	if err != nil {
		return false
	}
	link := &startupTUN{Device: raw, entered: make(chan int, 1), release: make(chan struct{})}
	dev := device.NewDevice(link, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	defer dev.Close()
	defer link.resume()
	select {
	case offset := <-link.entered:
		if offset != device.MessageTransportHeaderSize {
			return false
		}
		fmt.Printf("initial offset=%d\n", offset)
	case <-time.After(2 * time.Second):
		return false
	}
	file, err := ipc.UAPIOpen(name)
	if err != nil {
		return false
	}
	defer file.Close()
	listener, err := ipc.UAPIListen(name, file)
	if err != nil {
		return false
	}
	defer listener.Close()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		first := true
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			// The lab uses one operation per connection. Each client closes
			// after reading the UAPI status. Never export keys or raw responses.
			dev.IpcHandle(c)
			if first {
				state, err := dev.IpcGet()
				padding := "\ns4=16\n"
				if os.Getenv("ICESLAB_E4_AWG3_TUNNEL") == "1" {
					padding = "\ns4=20\n"
				}
				if err != nil || !strings.Contains("\n"+state, padding) {
					return
				}
				link.resume()
				first = false
			}
		}
	}()
	select {
	case <-signals:
		return true
	case <-stopped:
		return false
	case <-dev.Wait():
		return false
	}
}

func main() {
	if len(os.Args) != 3 || os.Args[1] != "-f" || !launch(os.Args[2]) {
		os.Exit(1)
	}
}
