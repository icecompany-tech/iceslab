package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/node/internal/certstore"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/connlog"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/mieru"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/mtproto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/naive"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/shadowsocks"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/singbox"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/coreinstall"
	"github.com/icecompany-tech/iceslab/apps/node/internal/firewall"
	"github.com/icecompany-tech/iceslab/apps/node/internal/geo"
	"github.com/icecompany-tech/iceslab/apps/node/internal/heartbeat"
	"github.com/icecompany-tech/iceslab/apps/node/internal/hopguard"
	"github.com/icecompany-tech/iceslab/apps/node/internal/metrics"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

const (
	defaultPort                = "1337"
	defaultHost                = "0.0.0.0"
	defaultAuthCallbackPort    = 9000
	defaultXrayPort            = 443
	defaultXrayConfigPath      = "/etc/xray/config.json"
	defaultXrayRealityDest     = "www.cloudflare.com:443"
	defaultXrayRealitySNI      = "www.cloudflare.com"
	defaultInboundsStorePath   = "/etc/iceslab-node/inbounds.json"
	defaultChainConfigPath     = "/etc/iceslab-node/chain/config.json"
	adapterStopShutdownTimeout = 10 * time.Second
	// defaultXrayMemLimitPercent: share of host RAM above which the agent
	// restarts xray instead of waiting for the kernel OOM killer. See
	// xrayMemoryCeiling for why it is a percentage and why it is this high.
	defaultXrayMemLimitPercent = 80
)

// version is the agent's release, set at build time with
// -ldflags "-X main.version=<tag>" (release.yml does), and reported on
// /healthz. A local build says "dev".
var version = "dev"

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "core-installer" || os.Args[1] == "core-installer-enroll") {
		var err error
		if os.Args[1] == "core-installer-enroll" {
			err = coreinstall.Enroll(os.Stdin)
		} else {
			ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer cancel()
			err = coreinstall.Run(ctx)
		}
		if err == coreinstall.ErrLegacyEnrollment {
			os.Exit(3)
		}
		if err != nil {
			slog.Error("local core installer", "error", err)
			os.Exit(1)
		}
		return
	}
	// `iceslab-node core-env`: the installer's question, answered before the
	// agent runs as a service. See runCoreEnv.
	if len(os.Args) > 1 && os.Args[1] == "core-file" {
		if err := coreFile(os.Args[2:]); err != nil {
			slog.Error("core-file", "error", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "core-env" {
		os.Exit(runCoreEnv(os.Stdin, os.Stdout, os.Stderr))
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	payloadEnv := os.Getenv("NODE_PAYLOAD")
	if payloadEnv == "" {
		logger.Error("NODE_PAYLOAD env is required")
		os.Exit(1)
	}

	pld, err := payload.Decode(payloadEnv)
	if err != nil {
		logger.Error("decode payload", "err", err)
		os.Exit(1)
	}

	// Phase 9: xray finds its geo lists in the directory the panel lays out,
	// and every xray this agent starts (the cores, `xray run -test`) inherits
	// the variable from here. Always set, with or without a geo push: an empty
	// directory makes xray look where it did before, its install directory
	// (common/platform/others.go:16-34 of xray 26.3.27). Set before any
	// adapter can start a process.
	geoDir := getenv("NODE_GEO_DIR", geo.DefaultDir)
	if err := os.Setenv("XRAY_LOCATION_ASSET", geoDir); err != nil {
		logger.Error("set XRAY_LOCATION_ASSET", "err", err)
		os.Exit(1)
	}

	awg, err := newStartupAWG(logger, pld.PanelClientFingerprint)
	if err != nil {
		logger.Error("invalid AWG startup configuration")
		os.Exit(1)
	}
	adapters := buildAdapters(logger, awg.adapter)
	shutdown := func() {
		stopAdapters(adapters, logger)
		awg.close()
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	inboundsStorePath := getenv("NODE_INBOUNDS_STORE", defaultInboundsStorePath)
	// The chain as its own process (phase 4). Registered whenever a sing-box
	// binary is around, which is the only thing it needs: unlike a core adapter
	// it serves no protocol, holds no users and is not chosen per inbound. A
	// node with no chain pushed to it simply never starts the process.
	//
	// Same binary the sing-box cores use. One install, two jobs, and the
	// version is pinned in bootstrap-singbox.sh for both.
	chainMgr := chain.New(chain.Config{
		BinaryPath: os.Getenv("SINGBOX_BINARY"),
		ConfigPath: getenv("CHAIN_CONFIG", defaultChainConfigPath),
		Logger:     logger,
		// The agent's lifetime: the chain process must not die with the push
		// request that started it (E21).
		Lifetime: ctx,
		// Phase 8: a leg tunnel's UDP port on its receiving end, and what
		// arrives on the interface (the leg's link-in on the inner address).
		OpenTunnel: func(c context.Context, iface string, listenPort int) {
			if listenPort > 0 {
				firewall.Allow(c, logger, listenPort, "udp")
			}
			firewall.AllowInOn(c, logger, iface)
		},
	})

	// The mTLS server pair: the renewed one on disk wins over the payload's
	// bootstrap pair (A-124).
	certs, err := certstore.Open(certstore.Config{
		Dir:            getenv("NODE_TLS_DIR", certstore.DefaultDir),
		CACertPEM:      pld.CACertPem,
		PayloadCertPEM: pld.NodeCertPem,
		PayloadKeyPEM:  pld.NodeKeyPem,
		Logger:         logger,
	})
	if err != nil {
		logger.Error("load node certificate", "err", err)
		awg.close()
		os.Exit(1)
	}

	gre, greErr := server.DetectGREStartup(ctx, os.Getenv("NODE_GRE_STATE_DIR"), os.Getenv("SINGBOX_BINARY"))
	if greErr != nil {
		logger.Warn("GRE startup unavailable", "err", greErr)
	}
	inventory, inventoryErr := addressinventory.New(pld.NodeID, os.Getenv("NODE_ADDRESS_REFLECTORS"))
	if inventoryErr != nil {
		logger.Warn("address inventory configuration rejected", "err", inventoryErr)
	}
	serverCfg := server.Config{
		GRE:               gre,
		Host:              getenv("NODE_HOST", defaultHost),
		Port:              getenv("NODE_PORT", defaultPort),
		Payload:           pld,
		Logger:            logger,
		Adapters:          adapters,
		AWGDevices:        awg.devices,
		AWGAbsent:         func() bool { return amneziawg.ManagedInterfacesAbsent(getenv("AMNEZIAWG_INTERFACE", "awg0")) },
		InboundsStorePath: inboundsStorePath,
		Chain:             chainMgr,
		Geo:               geo.NewStore(geoDir),
		ResolverProbe:     server.SystemResolverProbe,
		EnvFile:           getenv("ICESLAB_NODE_ENV", "/etc/iceslab-node/env"),
		HopGuard:          hopguard.New(logger),
		Certs:             certs,
		AgentVersion:      version,
		ConnLog: connlog.New(connlog.Config{
			Units: connlog.Units(os.Getenv("HYSTERIA_SERVICE_UNIT")),
			Tags:  []string{"iceslab-node", "hysteria"},
		}),
	}
	if inventory != nil {
		serverCfg.AddressInventory = inventory
	}
	if os.Getenv("NODE_NATIVE_GRE_INVENTORY") == "1" {
		source, err := diagnosticGREInventory(pld.NodeID)
		if err != nil {
			logger.Warn("native GRE diagnostic inventory unavailable")
		} else {
			serverCfg.NativeGREInventory = source
		}
	}
	if err := server.ConfigurePortCleanup(&serverCfg, os.LookupEnv); err != nil {
		logger.Error("invalid AWG port receipt configuration")
		awg.close()
		os.Exit(1)
	}
	srv, err := server.New(serverCfg)
	if err != nil && serverCfg.GRE != nil {
		logger.Warn("GRE control unavailable", "err", err)
		serverCfg.GRE = nil
		srv, err = server.New(serverCfg)
	}
	if err != nil {
		logger.Error("build server", "err", err)
		awg.close()
		os.Exit(1)
	}
	// Validate the pin, certificates and route registration before any
	// adapter restores peers. A malformed opt-in must not start legacy AWG.
	if awg.adapter != nil {
		if err := awg.adapter.PrepareDeviceStartup(awg.profiles); err != nil {
			logger.Error("AWG device state requires verification")
			awg.close()
			os.Exit(1)
		}
	}
	// Start all callbacks before serving the first panel request.
	for _, a := range adapters {
		if err := server.StartStoredAdapter(ctx, a, inboundsStorePath, logger); err != nil {
			logger.Error("start adapter", "name", a.Name(), "err", err)
			shutdown()
			os.Exit(1)
		}
	}

	if inventory != nil {
		go inventory.Run(ctx, logger)
	}

	// Slice 38: heartbeat self-destruct. Runs in the background, polls
	// the panel for "you are still wanted." On 410 Gone (3 in a row) it
	// cancels the root context, which makes srv.Run return; the rest of
	// shutdown happens via the existing stopAdapters path below. After
	// stopAdapters we exit with code 42, which the systemd unit treats
	// as "do not restart." Any other path falls through to a normal exit.
	// Slice 38 follow-up: process-start identifier. Sent in every heartbeat
	// so the panel can detect agent restart and re-issue applyInbounds +
	// addUser fan-out. Unix-nano is per-host monotonic and unique enough;
	// the panel side only byte-compares.
	agentStartTime := strconv.FormatInt(time.Now().UnixNano(), 10)

	selfDestruct := false
	if os.Getenv("ICESLAB_NODE_DISABLE_HEARTBEAT") != "1" {
		go heartbeat.Run(ctx, heartbeat.Config{
			PanelURL:       pld.PanelURL,
			HeartbeatToken: pld.HeartbeatToken,
			CACertPem:      pld.CACertPem,
			AgentStartTime: agentStartTime,
			OnGone: func(reason string) {
				logger.Warn("heartbeat triggered self-destruct, initiating shutdown", "reason", reason)
				selfDestruct = true
				cancel()
			},
		}, logger)
	} else {
		logger.Info("heartbeat: disabled via ICESLAB_NODE_DISABLE_HEARTBEAT=1")
	}

	if err := srv.Run(ctx); err != nil {
		logger.Error("server exited with error", "err", err)
	}

	shutdown()

	if selfDestruct {
		logger.Warn("self-destruct complete, exiting with code 42 (systemd will not restart)")
		os.Exit(42)
	}
}

// Keep the original auto-detection only for a node without either setting.
// Partial configuration must never silently start a legacy or config-only core.
func newStartupAWG(logger *slog.Logger, panelPin string) (*startupAWG, error) {
	return startupAWGAt(logger, panelPin, "")
}

func startupAWGAt(logger *slog.Logger, panelPin, configPath string) (*startupAWG, error) {
	awgBinPath := getenv("AMNEZIAWG_BIN", "/usr/bin/awg")
	awgQuickBinPath := getenv("AMNEZIAWG_QUICK_BIN", "/usr/bin/awg-quick")
	awgCfg := amneziawg.Config{
		ConfigPath:   configPath,
		AwgBin:       awgBinPath,
		AwgQuickBin:  awgQuickBinPath,
		SystemctlBin: getenv("SYSTEMCTL_BIN", "/usr/bin/systemctl"),
		// Ф7.1: the module the bootstrap built, honoured only while it is
		// the loaded one (amneziawg CoreVersion).
		ModuleVersion:    os.Getenv("AMNEZIAWG_MODULE_VERSION"),
		ModuleSrcVersion: os.Getenv("AMNEZIAWG_MODULE_SRCVERSION"),
		Inbound: amneziawg.InboundConfig{
			Interface: getenv("AMNEZIAWG_INTERFACE", "awg0"),
		},
	}

	return configureStartupAWG(logger, panelPin, awgCfg)
}

func buildAdapters(logger *slog.Logger, awg *amneziawg.Adapter) []core.CoreAdapter {
	adapters := []core.CoreAdapter{
		hysteria.New(hysteria.Config{
			AuthCallbackHost:   getenv("HYSTERIA_AUTH_HOST", "127.0.0.1"),
			AuthCallbackPort:   getenvInt("HYSTERIA_AUTH_PORT", defaultAuthCallbackPort),
			BinaryPath:         os.Getenv("HYSTERIA_BINARY"),
			ConfigPath:         os.Getenv("HYSTERIA_CONFIG"),
			Hostname:           os.Getenv("HYSTERIA_HOSTNAME"),
			ACMEEmail:          os.Getenv("HYSTERIA_ACME_EMAIL"),
			ListenPort:         getenvInt("HYSTERIA_LISTEN_PORT", 443),
			ServiceUnit:        os.Getenv("HYSTERIA_SERVICE_UNIT"),
			TrafficStatsListen: getenv("HYSTERIA_STATS_LISTEN", "127.0.0.1:9999"),
			TrafficStatsSecret: os.Getenv("HYSTERIA_STATS_SECRET"),
		}, logger),
	}

	// Xray adapter is always registered when XRAY_BINARY is set so that
	// ApplyInbound (panel push) can configure REALITY keys at runtime without
	// requiring them to be baked into the env file at install time.
	// If XRAY_REALITY_PRIVATE_KEY is already in env, the adapter pre-seeds its
	// config and starts xray immediately on boot.
	if os.Getenv("XRAY_BINARY") != "" {
		cfg, _ := buildXrayConfig()
		// buildXrayConfig returns zero Config when REALITY keys are not in env
		// (deferred-key flow). Still need BinaryPath so the adapter can spawn
		// xray after receiving ApplyInbound from the panel.
		if cfg.BinaryPath == "" {
			cfg.BinaryPath = os.Getenv("XRAY_BINARY")
			cfg.ConfigPath = getenv("XRAY_CONFIG", defaultXrayConfigPath)
			cfg.Inbound.ApiPort = getenvInt("XRAY_API_PORT", 8080)
		}
		cfg.MemoryLimitBytes = xrayMemoryCeiling(logger)
		adapters = append(adapters, xray.New(cfg, logger))
		logger.Info("xray adapter registered")
	}

	// Slice 24d: Shadowsocks shares the xray binary. We register the SS
	// adapter whenever XRAY_BINARY is set; the panel decides whether the
	// node actually has an SS inbound by either sending an ApplyInbound or
	// not. Adapter starts in deferred-method mode (no Method set) until the
	// first ApplyInbound flips it on.
	if os.Getenv("XRAY_BINARY") != "" {
		ssCfg := shadowsocks.Config{
			BinaryPath: os.Getenv("XRAY_BINARY"),
			ConfigPath: getenv("SHADOWSOCKS_CONFIG", "/etc/xray/shadowsocks.json"),
			Inbound: shadowsocks.InboundConfig{
				ListenPort: getenvInt("SHADOWSOCKS_PORT", 8388),
				ApiPort:    getenvInt("SHADOWSOCKS_API_PORT", 8081),
				Method:     os.Getenv("SHADOWSOCKS_METHOD"), // empty → deferred until ApplyInbound
			},
		}
		adapters = append(adapters, shadowsocks.New(ssCfg, logger))
		logger.Info("shadowsocks adapter registered")
	}

	// Slice 41: MTProto via 9seconds/mtg. Adapter waits for the panel to
	// push a Domain via ApplyInbound; until then it sits inert.
	if os.Getenv("MTG_BINARY") != "" {
		mtgCfg := mtproto.Config{
			BinaryPath: os.Getenv("MTG_BINARY"),
			ConfigPath: getenv("MTG_CONFIG", "/etc/mtg/config.toml"),
			Inbound: mtproto.InboundConfig{
				ListenPort: getenvInt("MTG_PORT", 443),
				StatsPort:  getenvInt("MTG_STATS_PORT", 3129),
				Domain:     os.Getenv("MTG_DOMAIN"), // empty → deferred until ApplyInbound
			},
		}
		adapters = append(adapters, mtproto.New(mtgCfg, logger))
		logger.Info("mtproto adapter registered")
	}

	// Slice 40: Mieru via enfein/mieru's `mita` server.
	if os.Getenv("MITA_BINARY") != "" {
		mieruCfg := mieru.Config{
			BinaryPath: os.Getenv("MITA_BINARY"),
			// mita reads JSON via `mita apply config <path.json>` (it then
			// stores its own protobuf-encoded copy at /etc/mita/server.conf.pb).
			ConfigPath: getenv("MITA_CONFIG", "/etc/mita/server.json"),
			Inbound: mieru.InboundConfig{
				ListenPort:   getenvInt("MITA_PORT", 2012),
				MTU:          getenvInt("MITA_MTU", 1400),
				LoggingLevel: getenv("MITA_LOG_LEVEL", "INFO"),
			},
		}
		adapters = append(adapters, mieru.New(mieruCfg, logger))
		logger.Info("mieru adapter registered")
	}

	if awg != nil {
		adapters = append(adapters, awg)
	}

	// Slice 20: NaiveProxy via Caddy + klzgrad/forwardproxy@naive plugin.
	// bootstrap-naive.sh builds a custom Caddy at /usr/local/bin/caddy-naive
	// (the upstream `caddy` package would lack the forward_proxy module).
	// Register unconditionally when that binary exists, that's our
	// "naive-capable node" probe, same pattern as amneziawg.
	//
	// Caught live cycle #8 reality-check 2026-05-13: adapter code shipped
	// with slice 20 but was never wired into the registry, so applyInbound
	// for naive landed with `no adapter for protocol, config persisted
	// but not applied live`. Hence the explicit registration here.
	caddyBinPath := getenv("CADDY_NAIVE_BIN", "/usr/local/bin/caddy-naive")
	if _, err := os.Stat(caddyBinPath); err == nil {
		naiveCfg := naive.Config{
			CaddyBin:      caddyBinPath,
			CaddyfilePath: getenv("NAIVE_CONFIG", "/etc/caddy/Caddyfile"),
			Inbound: naive.InboundConfig{
				ListenPort: getenvInt("NAIVE_PORT", 443),
			},
		}
		adapters = append(adapters, naive.New(naiveCfg, logger))
		logger.Info("naive adapter registered", "bin", caddyBinPath)
	}

	// sing-box engine, first protocol TUIC (slice singbox-S1). Registered when
	// SINGBOX_BINARY is set; bootstrap-singbox.sh installs the binary plus a
	// self-signed TLS cert (TUIC requires TLS). Inert until the panel pushes a
	// tuic inbound via ApplyInbound.
	if os.Getenv("SINGBOX_BINARY") != "" {
		singboxBin := os.Getenv("SINGBOX_BINARY")
		// Stats client: a dedicated SINGBOX_STATS_BIN wins, else reuse XRAY_BINARY
		// when the node also runs xray. Empty -> zero counters (graceful).
		singboxStatsBin := getenv("SINGBOX_STATS_BIN", os.Getenv("XRAY_BINARY"))

		// One sing-box engine, one adapter per protocol. On a node only the
		// protocol whose inbound the panel pushes actually spawns sing-box;
		// the other stays inert. Distinct config path + stats port so they
		// never collide if both ever run on one host.
		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:     "tuic",
			BinaryPath:   singboxBin,
			ConfigPath:   getenv("SINGBOX_CONFIG", "/etc/sing-box/config.json"),
			CertPath:     getenv("SINGBOX_CERT", "/etc/sing-box/cert.pem"),
			KeyPath:      getenv("SINGBOX_KEY", "/etc/sing-box/key.pem"),
			StatsListen:  getenv("SINGBOX_API_LISTEN", "127.0.0.1:8082"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (tuic) adapter registered")

		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:     "anytls",
			BinaryPath:   singboxBin,
			ConfigPath:   getenv("SINGBOX_ANYTLS_CONFIG", "/etc/sing-box/anytls.json"),
			CertPath:     getenv("SINGBOX_CERT", "/etc/sing-box/cert.pem"),
			KeyPath:      getenv("SINGBOX_KEY", "/etc/sing-box/key.pem"),
			StatsListen:  getenv("SINGBOX_ANYTLS_API_LISTEN", "127.0.0.1:8083"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (anytls) adapter registered")

		// Engine-choice (EC2): vless/vmess/trojan via the sing-box engine. Inert
		// until the panel pushes an xray inbound pinned to engine=singbox. No
		// cert/key (REALITY carries its own key); distinct config + stats port.
		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:     "xray",
			BinaryPath:   singboxBin,
			ConfigPath:   getenv("SINGBOX_XRAY_CONFIG", "/etc/sing-box/xray.json"),
			StatsListen:  getenv("SINGBOX_XRAY_API_LISTEN", "127.0.0.1:8084"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (xray-family) adapter registered")

		// Engine-choice (EC4): hysteria2 via the sing-box engine. TLS is
		// mandatory; reuses the self-signed cert from bootstrap-singbox.sh (like
		// tuic). Per-user password = HysteriaPassword. Distinct config + stats port.
		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:     "hysteria",
			BinaryPath:   singboxBin,
			ConfigPath:   getenv("SINGBOX_HY2_CONFIG", "/etc/sing-box/hy2.json"),
			CertPath:     getenv("SINGBOX_CERT", "/etc/sing-box/cert.pem"),
			KeyPath:      getenv("SINGBOX_KEY", "/etc/sing-box/key.pem"),
			StatsListen:  getenv("SINGBOX_HY2_API_LISTEN", "127.0.0.1:8085"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (hysteria2) adapter registered")

		// Engine-choice (EC3): shadowsocks (SS2022) via the sing-box engine. No
		// TLS (SS has its own AEAD). Per-user uPSK is derived on the node from
		// xrayUuid (matches the xray SS adapter + the subscription URI). Distinct
		// config + stats port; no cert needed.
		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:    "shadowsocks",
			BinaryPath:  singboxBin,
			ConfigPath:  getenv("SINGBOX_SS_CONFIG", "/etc/sing-box/ss.json"),
			StatsListen: getenv("SINGBOX_SS_API_LISTEN", "127.0.0.1:8086"),
			// Users handed over the ssm-api instead of a restart, and counted
			// there with any build of sing-box (A-119).
			SSMListen:    getenv("SINGBOX_SS_SSM_LISTEN", "127.0.0.1:8088"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (shadowsocks) adapter registered")

		// ShadowTLS (sing-box): TLS-camouflage wrapper that detours to an inner
		// single-key shadowsocks. No cert/key (it fronts a real handshake to the
		// camouflage site). Distinct config + stats port.
		adapters = append(adapters, singbox.New(singbox.Config{
			Protocol:     "shadowtls",
			BinaryPath:   singboxBin,
			ConfigPath:   getenv("SINGBOX_SHADOWTLS_CONFIG", "/etc/sing-box/shadowtls.json"),
			StatsListen:  getenv("SINGBOX_SHADOWTLS_API_LISTEN", "127.0.0.1:8087"),
			XrayStatsBin: singboxStatsBin,
		}, logger))
		logger.Info("singbox (shadowtls) adapter registered")
	}

	return withAbsentEngines(adapters)
}

// knownEngines is every engine the agent can run, each under the protocol it
// serves natively, which is the name its row carries when it is absent.
var knownEngines = []struct{ protocol, engine string }{
	{"xray", "xray"},
	{"tuic", "singbox"},
	{"hysteria", "hysteria"},
	{"amneziawg", "amneziawg"},
	{"naive", "naive"},
	{"mtproto", "mtproto"},
	{"mieru", "mieru"},
}

// withAbsentEngines adds a stand-in for every known engine nothing above
// registered, so the node reports it as `installed: false` instead of leaving
// it out (see core.Absent). An engine that IS registered keeps its adapters and
// their own answer; hysteria is always registered and never needs one.
func withAbsentEngines(adapters []core.CoreAdapter) []core.CoreAdapter {
	have := map[string]bool{}
	for _, a := range adapters {
		have[a.Engine()] = true
	}
	for _, k := range knownEngines {
		if !have[k.engine] {
			adapters = append(adapters, core.NewAbsent(k.protocol, k.engine))
		}
	}
	return adapters
}

// xrayMemoryCeiling turns XRAY_MEM_LIMIT_PERCENT into the byte figure the
// subprocess watchdog compares RSS against. Returns 0 (watchdog disarmed) when
// the percentage is 0 or host RAM can't be read.
//
// Percent of host RAM rather than an absolute number: the same agent build runs
// on a 1 GB VPS and a 32 GB one, and an absolute default would be either
// useless on the big box or a restart storm on the small one.
//
// Default 80: the ceiling must mean "this is about to end badly", not "more
// than I expected". A restart drops every live connection (xray has no drain),
// so firing early costs users more than it saves. Set 0 to disable.
func xrayMemoryCeiling(logger *slog.Logger) uint64 {
	pct := getenvInt("XRAY_MEM_LIMIT_PERCENT", defaultXrayMemLimitPercent)
	if pct <= 0 {
		logger.Info("xray memory ceiling disabled (XRAY_MEM_LIMIT_PERCENT=0)")
		return 0
	}
	if pct > 100 {
		logger.Warn("XRAY_MEM_LIMIT_PERCENT above 100, clamping", "value", pct)
		pct = 100
	}
	total, err := metrics.TotalRAMBytes()
	if err != nil {
		// Dev box (Windows) or an unreadable /proc/meminfo. Disarm rather than
		// guess: a wrong ceiling restarts a healthy core.
		logger.Warn("xray memory ceiling disabled: cannot read host RAM", "err", err)
		return 0
	}
	limit := total / 100 * uint64(pct)
	logger.Info("xray memory ceiling armed",
		"percent", pct, "limitBytes", limit, "hostRamBytes", total)
	return limit
}

func buildXrayConfig() (xray.Config, bool) {
	privateKey := os.Getenv("XRAY_REALITY_PRIVATE_KEY")
	if privateKey == "" {
		return xray.Config{}, false
	}
	shortIDs := splitCSV(os.Getenv("XRAY_REALITY_SHORT_IDS"))
	serverNames := splitCSV(getenv("XRAY_REALITY_SERVER_NAMES", defaultXrayRealitySNI))

	return xray.Config{
		BinaryPath: os.Getenv("XRAY_BINARY"),
		ConfigPath: getenv("XRAY_CONFIG", defaultXrayConfigPath),
		Inbound: xray.InboundConfig{
			ListenPort:         getenvInt("XRAY_PORT", defaultXrayPort),
			ApiPort:            getenvInt("XRAY_API_PORT", 8080),
			RealityDest:        getenv("XRAY_REALITY_DEST", defaultXrayRealityDest),
			RealityServerNames: serverNames,
			RealityPrivateKey:  privateKey,
			RealityShortIDs:    shortIDs,
		},
	}, true
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func stopAdapters(adapters []core.CoreAdapter, logger *slog.Logger) {
	stopCtx, cancel := context.WithTimeout(context.Background(), adapterStopShutdownTimeout)
	defer cancel()
	for _, a := range adapters {
		if err := a.Stop(stopCtx); err != nil {
			logger.Error("stop adapter", "name", a.Name(), "err", err)
		}
	}
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
