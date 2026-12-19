package geosets

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type Change struct {
	Name, URL, SHA256Source, SHA256 *string
	RefreshHours                    *int32
}
type Upload struct {
	Filename string
	Bytes    []byte
	SHA256   string
}
type Reference struct {
	Kind string    `json:"kind"`
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}
type FilePlan struct {
	ID      uuid.UUID
	Missing bool
}
type RolloutFacts struct {
	Nodes         []FilePlan
	Breaks        any
	BrokenEntries []string
}

type WriteHooks struct {
	Project    func(context.Context, Tx, uuid.UUID) (any, error)
	References func(context.Context, Tx, string) ([]Reference, error)
	Plan       func(context.Context, Tx, uuid.UUID) (RolloutFacts, error)
	MovePin    func(context.Context, Tx, uuid.UUID, uuid.UUID, uuid.UUID) (bool, error)
	Sync       func(context.Context, Tx, uuid.UUID) error
	Fetch      func(context.Context, Tx, uuid.UUID) error
}

func refusal(code, message string, fields map[string]any) error {
	return &kernel.Refusal{Code: code, Message: message, Fields: fields}
}
func invalid(reason, message string) error {
	return refusal("GEO_SET_INVALID", message, map[string]any{"reason": reason})
}

var validName = regexp.MustCompile("^[a-z0-9-]{1,32}$")
var shaHex = regexp.MustCompile("^[a-fA-F0-9]{64}$")

func checkName(name string) error {
	if !validName.MatchString(name) {
		return invalid("name", `a name is 1 to 32 of a-z, 0-9 and "-": it becomes ext:<name>:<tag> and a file name on the node`)
	}
	if name == "geoip" || name == "geosite" {
		return invalid("name-reserved", fmt.Sprintf(`"%s" is the built-in set's name: geosite:<tag> and geoip:<tag> already mean it`, name))
	}
	return nil
}
func checkURL(s string) error {
	u, e := url.Parse(s)
	if e != nil || u.Scheme == "" {
		return invalid("url", fmt.Sprintf("%q is not a URL", s))
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return invalid("url", fmt.Sprintf("only http and https are fetched, not %s:", u.Scheme))
	}
	h := strings.ToLower(u.Hostname())
	h = strings.TrimSuffix(h, ".")
	if h == "" || u.User != nil {
		return invalid("url", "a public HTTP URL without credentials is required")
	}
	ip, e := netip.ParseAddr(h)
	blocked := h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".local")
	if e == nil {
		blocked = blocked || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4In6() || netip.MustParsePrefix("64:ff9b::/96").Contains(ip) || netip.MustParsePrefix("0.0.0.0/8").Contains(ip)
	}
	if blocked {
		return invalid("url", fmt.Sprintf("the host %s is not fetched (loopback, private or metadata)", u.Hostname()))
	}
	return nil
}
func checkedSHA(mode string, v *string) (*string, error) {
	if mode == "sidecar" {
		return nil, nil
	}
	if mode != "manual" || v == nil || !shaHex.MatchString(*v) {
		return nil, invalid("sha256", "sha256 is set to manual: give the file's sha256, 64 hex characters")
	}
	s := strings.ToLower(*v)
	return &s, nil
}
func checkUploadSHA(s string) error {
	if s != "" && !shaHex.MatchString(s) {
		return invalid("sha256", "the file's sha256 is 64 hex characters")
	}
	return nil
}
func inUse(what string, refs []Reference) error {
	labels := make([]string, 0, len(refs))
	for _, r := range refs {
		labels = append(labels, fmt.Sprintf("%s %q", r.Kind, r.Name))
	}
	return refusal("GEO_SET_IN_USE", what+": rules still name this set ("+strings.Join(labels, ", ")+")", map[string]any{"uses": refs})
}
func nameClash(name string) error {
	return refusal("GEO_SET_NAME_TAKEN", fmt.Sprintf("a geo set named %q already exists", name), nil)
}
