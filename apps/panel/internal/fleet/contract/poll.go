package contract

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
)

// PollNode is the scheduling snapshot. An observation can only replace this row version.
type PollNode struct {
	ID                                                 uuid.UUID
	Address, Status                                    string
	ChainExpected                                      bool
	ConsumptionMultiplierTenths                        int32
	AppliedRevision, DesiredRevision                   int64
	version                                            string
	protocol                                           string
	singbox                                            bool
	intended                                           []string
	oldRestarts, oldCores, oldPolicy, oldGeo, oldChain []byte
	coreVersion                                        *string
	certEnd                                            *time.Time
	certFromHandshake                                  bool
}

type PollUserStats struct {
	UserID     string `json:"userId"`
	BytesIn    int64  `json:"bytesIn"`
	BytesOut   int64  `json:"bytesOut"`
	Cumulative *bool  `json:"cumulative,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
	Engine     string `json:"engine,omitempty"`
}
type PollCoreTotal struct {
	Protocol   string `json:"protocol"`
	Engine     string `json:"engine"`
	BytesIn    int64  `json:"bytesIn"`
	BytesOut   int64  `json:"bytesOut"`
	Cumulative bool   `json:"cumulative"`
	NoData     bool   `json:"noData,omitempty"`
}
type PollLingering struct {
	Email    string `json:"email"`
	Sessions int64  `json:"sessions"`
}
type PollStats struct {
	Users         []PollUserStats  `json:"users"`
	Uptime        int64            `json:"uptime"`
	TotalBytesIn  int64            `json:"totalBytesIn"`
	TotalBytesOut int64            `json:"totalBytesOut"`
	Cumulative    bool             `json:"cumulative,omitempty"`
	Cores         []PollCoreTotal  `json:"cores,omitempty"`
	Lingering     *[]PollLingering `json:"lingering,omitempty"`
}

type PollReservedPort struct {
	Owner     string `json:"owner"`
	Port      int    `json:"port"`
	Transport string `json:"transport"`
}
type PollRestarts struct {
	Core             string `json:"core"`
	Total            int64  `json:"total"`
	Crash            int64  `json:"crash"`
	Memory           int64  `json:"memory"`
	LastAt           string `json:"lastAt"`
	LastReason       string `json:"lastReason"`
	SinceAt          string `json:"sinceAt"`
	MemoryLimitBytes uint64 `json:"memoryLimitBytes,omitempty"`
	RSSBytes         uint64 `json:"rssBytes,omitempty"`
}
type PollCoreTLS struct {
	Source     string `json:"source"`
	CertSHA256 string `json:"certSha256,omitempty"`
	NotAfter   string `json:"notAfter,omitempty"`
}
type PollAdapter struct {
	Name           string              `json:"name"`
	Engine         *string             `json:"engine,omitempty"`
	Running        bool                `json:"running"`
	Version        string              `json:"version,omitempty"`
	ToolsVersion   string              `json:"toolsVersion,omitempty"`
	AWGProtocol    int                 `json:"awgProtocol,omitempty"`
	AWGGenerations *[]int              `json:"awgGenerations,omitempty"`
	Provisioned    *bool               `json:"provisioned,omitempty"`
	Installed      *bool               `json:"installed,omitempty"`
	RendersPolicy  *bool               `json:"rendersPolicy,omitempty"`
	RendersDNS     *bool               `json:"rendersDns,omitempty"`
	RendersSockopt *bool               `json:"rendersSockopt,omitempty"`
	CountsUsers    *bool               `json:"countsUsers,omitempty"`
	Reason         string              `json:"reason,omitempty"`
	Error          string              `json:"error,omitempty"`
	ReservedPorts  *[]PollReservedPort `json:"reservedPorts,omitempty"`
	TLS            *PollCoreTLS        `json:"tls,omitempty"`
	Restarts       *PollRestarts       `json:"restarts,omitempty"`
}
type PollChain struct {
	Running       bool               `json:"running"`
	Version       string             `json:"version,omitempty"`
	Error         string             `json:"error,omitempty"`
	ReservedPorts []PollReservedPort `json:"reservedPorts"`
}
type PollGeo struct {
	Version *string `json:"version"`
	Files   []struct {
		Name   string `json:"name"`
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
	} `json:"files"`
}
type PollPolicy struct {
	Drawing  string `json:"drawing"`
	NotDrawn []struct {
		Exit      string `json:"exit"`
		Direction int    `json:"direction"`
	} `json:"notDrawn"`
	RenderedAt string `json:"renderedAt"`
}
type PollInstaller struct {
	Version    int    `json:"version"`
	WebVersion string `json:"webVersion,omitempty"`
}
type PollHealth struct {
	GRETunnelV1        bool           `json:"greTunnelV1,omitempty"`
	GREApplyV1         bool           `json:"greApplyV1,omitempty"`
	GRERenewalV1       bool           `json:"greRenewalV1,omitempty"`
	GREMultiProtocolV1 bool           `json:"greMultiProtocolV1,omitempty"`
	PersonalSourceV1   bool           `json:"personalSourceV1,omitempty"`
	SharedSourceV1     bool           `json:"sharedSourceV1,omitempty"`
	GeoRestorePending  bool           `json:"geoRestorePending,omitempty"`
	Status             string         `json:"status"`
	Reason             string         `json:"reason,omitempty"`
	Cores              []PollAdapter  `json:"cores"`
	Chain              *PollChain     `json:"chain,omitempty"`
	Geo                *PollGeo       `json:"geo,omitempty"`
	Policy             *PollPolicy    `json:"policy,omitempty"`
	Arch               string         `json:"arch,omitempty"`
	ChainEngine        string         `json:"chainEngine,omitempty"`
	CoreInstallations  *PollInstaller `json:"coreInstallations,omitempty"`
	DeclaredEngines    *[]string      `json:"declaredEngines,omitempty"`
	CertNotAfter       string         `json:"certNotAfter,omitempty"`
	presentedUntil     time.Time
}

func (p PollHealth) State(chainExpected bool) string {
	if chainExpected && p.Chain != nil && !p.Chain.Running {
		return "degraded"
	}
	if p.Status == "ok" {
		return "online"
	}
	return "degraded"
}
func textUnits(s string) int { return len(utf16.Encode([]rune(s))) }
func cutUnits(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}
func (p PollHealth) message(chainExpected bool) *string {
	if chainExpected && p.Chain != nil && !p.Chain.Running {
		r := p.Chain.Error
		if r == "" {
			r = "not running"
		}
		s := cutUnits("chain-process: "+r, 200)
		return &s
	}
	if p.Status == "ok" {
		return nil
	}
	parts := []string{}
	if p.Reason != "" {
		parts = append(parts, p.Reason)
	}
	var down []string
	for _, a := range p.Cores {
		if !a.Running && (a.Provisioned == nil || *a.Provisioned) {
			down = append(down, a.Name)
		}
	}
	if len(down) > 0 {
		parts = append(parts, "not running: "+strings.Join(down, ", "))
	}
	s := strings.Join(parts, "; ")
	if s == "" {
		s = "agent reports degraded without a core reason"
	}
	if textUnits(s) > 200 {
		out := ""
		for _, part := range parts {
			lead := ""
			if out != "" {
				lead = out + "; "
			}
			if textUnits(lead+part) <= 199 {
				out = lead + part
				continue
			}
			taken := ""
			for _, item := range strings.Split(part, ", ") {
				v := item
				if taken != "" {
					v = taken + ", " + item
				}
				if textUnits(lead+v) > 199 {
					break
				}
				taken = v
			}
			if taken != "" {
				out = lead + taken
			}
			break
		}
		if out == "" {
			out = cutUnits(s, 199)
		}
		s = out + "РІР‚В¦"
	}
	return &s
}
func engineSet(in []string) []string {
	out := []string{}
	for _, e := range []string{"xray", "hysteria", "singbox", "amneziawg", "naive", "mieru", "mtproto"} {
		if slices.Contains(in, e) {
			out = append(out, e)
		}
	}
	return out
}
func (p PollHealth) validate() bool {
	if (p.Status != "ok" && p.Status != "degraded") || p.Cores == nil {
		return false
	}
	for _, c := range p.Cores {
		if c.Name == "" || len(c.Version) > 32 || len(c.Name) > 128 {
			return false
		}
		if r := c.Restarts; r != nil && (r.Crash < 0 || r.Memory < 0 || r.Crash > math.MaxInt64-r.Memory) {
			return false
		}
	}
	return true
}
func (p PollStats) validate() bool {
	if p.Uptime < 0 || p.TotalBytesIn < 0 || p.TotalBytesOut < 0 {
		return false
	}
	for _, u := range p.Users {
		if u.UserID == "" || len(u.UserID) > 1024 || u.BytesIn < 0 || u.BytesOut < 0 {
			return false
		}
	}
	for _, c := range p.Cores {
		if c.Protocol == "" || c.Engine == "" || c.BytesIn < 0 || c.BytesOut < 0 {
			return false
		}
	}
	if p.Lingering != nil {
		for _, u := range *p.Lingering {
			if u.Email == "" || u.Sessions < 0 {
				return false
			}
		}
	}
	return true
}
func (p PollHealth) inventory() ([]byte, error) {
	// Fleet stores inventory independently of instantaneous running state and the restart tally.
	type inventory struct {
		GRETunnelV1        bool             `json:"greTunnelV1,omitempty"`
		GREApplyV1         bool             `json:"greApplyV1,omitempty"`
		GRERenewalV1       bool             `json:"greRenewalV1,omitempty"`
		GREMultiProtocolV1 bool             `json:"greMultiProtocolV1,omitempty"`
		PersonalSourceV1   bool             `json:"personalSourceV1,omitempty"`
		SharedSourceV1     bool             `json:"sharedSourceV1,omitempty"`
		Arch               string           `json:"arch,omitempty"`
		ChainEngine        string           `json:"chainEngine,omitempty"`
		Installer          *PollInstaller   `json:"coreInstallations,omitempty"`
		Cores              []map[string]any `json:"cores"`
	}
	i := inventory{
		GRETunnelV1: p.GRETunnelV1, GREApplyV1: p.GRETunnelV1 && p.GREApplyV1,
		GRERenewalV1:       p.GRETunnelV1 && p.GREApplyV1 && p.GRERenewalV1,
		GREMultiProtocolV1: p.GRETunnelV1 && p.GREApplyV1 && p.GRERenewalV1 && p.GREMultiProtocolV1,
		PersonalSourceV1:   p.PersonalSourceV1,
		SharedSourceV1:     p.PersonalSourceV1 && p.SharedSourceV1,
		Cores:              make([]map[string]any, 0, len(p.Cores)),
	}
	if slices.Contains([]string{"amd64", "arm64", "armv7"}, p.Arch) {
		i.Arch = p.Arch
	}
	if len(engineSet([]string{p.ChainEngine})) != 0 {
		i.ChainEngine = p.ChainEngine
	}
	if inst := p.CoreInstallations; inst != nil && inst.Version == 1 {
		v := *inst
		if len(v.WebVersion) != 40 || strings.Trim(v.WebVersion, "0123456789abcdef") != "" {
			v.WebVersion = ""
		}
		i.Installer = &v
	}
	for _, a := range p.Cores {
		if a.AWGProtocol != 1 && a.AWGProtocol != 3 {
			a.AWGProtocol = 0
		}
		if a.AWGGenerations != nil {
			v := []int{}
			for _, g := range *a.AWGGenerations {
				if g == 1 || g == 3 {
					v = append(v, g)
				}
			}
			a.AWGGenerations = &v
		}
		v, err := json.Marshal(a)
		if err != nil {
			return nil, errors.New("invalid adapter inventory")
		}
		var m map[string]any
		if json.Unmarshal(v, &m) != nil {
			return nil, errors.New("invalid adapter inventory")
		}
		delete(m, "running")
		delete(m, "restarts")
		i.Cores = append(i.Cores, m)
	}
	b, e := json.Marshal(i)
	if e != nil {
		return nil, errors.New("invalid core inventory")
	}
	return b, nil
}
