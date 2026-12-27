package migrationpreview

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Report is a preview only. Digests are present only for an unambiguous pair.
type Report struct {
	Schema        int       `json:"schema"`
	Created       int       `json:"wouldCreate"`
	Changed       int       `json:"wouldUpdate"`
	Unchanged     int       `json:"unchanged"`
	Blocked       int       `json:"blocked"`
	CurrentDigest string    `json:"currentDigest,omitempty"`
	DesiredDigest string    `json:"desiredDigest,omitempty"`
	Rows          []*Result `json:"rows"`
}

// Result references one-based source rows. Omit real identities, IPs and amounts
// from diagnostics, including when the source has duplicate external IDs.
type Result struct {
	Current      []int    `json:"currentRows,omitempty"`
	Desired      []int    `json:"desiredRows,omitempty"`
	Action       string   `json:"action"`
	Fields       []string `json:"changedFields,omitempty"`
	Issues       []string `json:"issues,omitempty"`
	ClientAction string   `json:"clientAction,omitempty"`
}

func (r *Result) block(code string) {
	if !slices.Contains(r.Issues, code) {
		r.Issues = append(r.Issues, code)
	}
}

func identifier(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\t\x00\uFFFD")
}

func validTime(s string) bool {
	if len(s) != len("2006-01-02T15:04:05Z") {
		return false
	}
	t, err := time.Parse(time.RFC3339, s)
	return err == nil && !t.IsZero() && t.UTC().Format(time.RFC3339) == s
}

func validStatus(s string) bool { return s == "active" || s == "paused" || s == "disabled" }

func normalizeIP(s string) string {
	ip, err := netip.ParseAddr(s)
	if ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	if err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4() && (ip.As4()[0] == 0 || ip.As4()[0] >= 240 || ip.As4()[0] == 100 && ip.As4()[1]&0xc0 == 64) {
		return ""
	}
	return ip.String()
}

func checkAccount(a *account, row *Result) {
	if !identifier(a.ExternalID) || !identifier(a.Plan) || !validStatus(a.Status) || !validTime(a.PaidUntil) || !validTime(a.ResetAt) || a.RemainingBytes < 0 || a.DeviceLimit < 0 {
		row.block("INVALID_ACCOUNT")
	}
	for _, list := range [][]string{a.Rights, a.Denied} {
		slices.Sort(list)
		for i, id := range list {
			if !identifier(id) || (i > 0 && id == list[i-1]) {
				row.block("INVALID_ENTITLEMENT")
			}
		}
	}
	slices.SortFunc(a.Leases, func(x, y lease) int { return cmp.Compare(x.ID, y.ID) })
	for i, l := range a.Leases {
		if !identifier(l.ID) || !identifier(l.NodeID) || !validTime(l.Until) || !validStatus(l.Status) ||
			(l.Kind != "ip" && l.Kind != "dedicated_node") || len(l.Addresses) == 0 || (l.Kind == "ip" && len(l.Addresses) != 1) {
			row.block("INVALID_LEASE")
		}
		if i > 0 && a.Leases[i-1].ID == l.ID {
			row.block("DUPLICATE_LEASE")
		}
		for k, pair := range l.Addresses {
			src, dst := normalizeIP(pair.Source), normalizeIP(pair.Target)
			l.Addresses[k].Source, l.Addresses[k].Target = src, dst
			switch {
			case src == "" || dst == "":
				row.block("INVALID_PUBLIC_IP")
			case src != dst && pair.Keep:
				row.block("REQUIRED_IP_CHANGED")
			case src != dst && !pair.Approved:
				row.block("REPLACEMENT_NOT_APPROVED")
			}
		}
		slices.SortFunc(l.Addresses, func(x, y address) int { return cmp.Compare(x.Source, y.Source) })
	}
}

type claim struct {
	owner   *Result
	leaseID string
}

func conflict(a, b *Result, code string) {
	a.block(code)
	b.block(code)
}

// Keep current claims until cleanup has been independently confirmed. Missing,
// paused and disabled owners do not implicitly release a resource.
func checkClaims(b batch, rows map[string]*Result) {
	purchases := map[string]*Result{}
	public := map[string]claim{}
	nodes := map[string]claim{}
	for _, snapshot := range [][]account{b.Current, b.Desired} {
		for _, a := range snapshot {
			r := rows[a.ExternalID]
			for _, l := range a.Leases {
				if prev := purchases[l.ID]; prev != nil && prev != r {
					conflict(prev, r, "LEASE_OWNER_CONFLICT")
				} else {
					purchases[l.ID] = r
				}
				if l.Kind == "dedicated_node" {
					c := claim{r, l.ID}
					if prev, ok := nodes[l.NodeID]; ok && prev != c {
						conflict(prev.owner, r, "NODE_CONFLICT")
					} else {
						nodes[l.NodeID] = c
					}
				}
			}
		}
	}
	for _, snapshot := range [][]account{b.Current, b.Desired} {
		seen := map[string]*Result{}
		sources := map[string]*Result{}
		for _, a := range snapshot {
			r := rows[a.ExternalID]
			for _, l := range a.Leases {
				c := claim{r, l.ID}
				if prev, ok := nodes[l.NodeID]; ok && prev != c {
					conflict(prev.owner, r, "NODE_CONFLICT")
				}
				for _, p := range l.Addresses {
					if prev := sources[p.Source]; prev != nil {
						conflict(prev, r, "SOURCE_IP_CONFLICT")
					}
					sources[p.Source] = r
					if prev := seen[p.Target]; prev != nil {
						conflict(prev, r, "IP_CONFLICT")
					}
					seen[p.Target] = r
					if prev, ok := public[p.Target]; ok && prev != c {
						conflict(prev.owner, r, "IP_CONFLICT")
					} else {
						public[p.Target] = c
					}
				}
			}
		}
	}
}

// A status downgrade can suspend a paid resource even if its ID survives.
func downgraded(old, next string) bool {
	return old == "active" && next != "active" || old == "paused" && next == "disabled"
}

func compareLeases(before, after []lease, r *Result) {
	desired := map[string]lease{}
	for _, l := range after {
		desired[l.ID] = l
	}
	for _, old := range before {
		next, found := desired[old.ID]
		if !found {
			r.block("LEASE_MISSING")
			continue
		}
		if downgraded(old.Status, next.Status) {
			r.block("LEASE_STATUS_DOWNGRADED")
		}
		if old.Kind == "dedicated_node" && next.NodeID != old.NodeID {
			r.block("DEDICATED_NODE_CHANGED")
		}
		if next.Until < old.Until {
			r.block("LEASE_SHORTENED")
		}
		if next.Kind != old.Kind {
			r.block("LEASE_KIND_CHANGED")
		}
		previous := map[string]address{}
		for _, p := range old.Addresses {
			previous[p.Source] = p
		}
		for _, p := range next.Addresses {
			if prev, ok := previous[p.Source]; ok {
				if prev.Keep && !p.Keep {
					r.block("RETENTION_DOWNGRADE")
				}
				if prev.Target != p.Target && !p.Approved {
					r.block("REPLACEMENT_NOT_APPROVED")
				}
				delete(previous, p.Source)
			}
		}
		if len(previous) > 0 {
			r.block("SOURCE_IP_MISSING")
		}
	}
}

func delta(old, next account, r *Result) {
	add := func(field string, changed bool) {
		if changed {
			r.Fields = append(r.Fields, field)
		}
	}
	// Dates have a fixed UTC representation. A shorter paid period or
	// removal of a deny rule needs independent reconciliation before transfer.
	if next.PaidUntil < old.PaidUntil {
		r.block("PAID_TERM_SHORTENED")
	}
	if next.ResetAt < old.ResetAt {
		r.block("RESET_MOVED_BACK")
	}
	if downgraded(old.Status, next.Status) {
		r.block("ACCOUNT_STATUS_DOWNGRADED")
	}
	if next.DeviceLimit < old.DeviceLimit {
		r.block("DEVICE_LIMIT_REDUCED")
	}
	for _, id := range old.Rights {
		if _, ok := slices.BinarySearch(next.Rights, id); !ok {
			r.block("RIGHT_REMOVED")
		}
		_, wasDenied := slices.BinarySearch(old.Denied, id)
		if _, denied := slices.BinarySearch(next.Denied, id); denied && !wasDenied {
			r.block("RIGHT_NOW_DENIED")
		}
	}
	for _, id := range old.Denied {
		if _, ok := slices.BinarySearch(next.Denied, id); !ok {
			r.block("DENIAL_REMOVED")
			break
		}
	}
	add("plan", old.Plan != next.Plan)
	add("status", old.Status != next.Status)
	add("paidUntil", old.PaidUntil != next.PaidUntil)
	add("remainingBytes", old.RemainingBytes != next.RemainingBytes)
	add("resetAt", old.ResetAt != next.ResetAt)
	add("deviceLimit", old.DeviceLimit != next.DeviceLimit)
	add("rights", !slices.Equal(old.Rights, next.Rights))
	add("denied", !slices.Equal(old.Denied, next.Denied))
	changed := !slices.EqualFunc(old.Leases, next.Leases, func(a, b lease) bool {
		return a.ID == b.ID && a.NodeID == b.NodeID && a.Until == b.Until && a.Kind == b.Kind && a.Status == b.Status && slices.Equal(a.Addresses, b.Addresses)
	})
	add("leases", changed)
	if changed {
		compareLeases(old.Leases, next.Leases, r)
	}
}

// Sort only after recording the input positions. All component sets are already
// normalized, so reordering the export cannot create a spurious obligation.
func digest(accounts []account) (string, error) {
	slices.SortFunc(accounts, func(a, b account) int { return cmp.Compare(a.ExternalID, b.ExternalID) })
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(accounts); err != nil {
		return "", fmt.Errorf("encode normalized obligations: %w", err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func compare(b batch) (Report, error) {
	report := Report{Schema: 1, Rows: []*Result{}}
	if len(b.Current) == 0 && len(b.Desired) == 0 {
		// Neither snapshot identifies an owner. This review is batch-wide.
		report.Blocked = 1
		report.Rows = append(report.Rows, &Result{Action: "review", Issues: []string{"EMPTY_BATCH"}})
		return report, nil
	}
	rows := map[string]*Result{}
	for side, snapshot := range [][]account{b.Current, b.Desired} {
		for i := range snapshot {
			a := &snapshot[i]
			r := rows[a.ExternalID]
			if r == nil {
				r = &Result{}
				rows[a.ExternalID] = r
				report.Rows = append(report.Rows, r)
			}
			if side == 0 {
				r.Current = append(r.Current, i+1)
			} else {
				r.Desired = append(r.Desired, i+1)
			}
			checkAccount(a, r)
		}
	}
	checkClaims(b, rows)
	for _, r := range report.Rows {
		switch {
		case len(r.Current) > 1 || len(r.Desired) > 1:
			r.block("DUPLICATE_EXTERNAL_ID")
		case len(r.Desired) == 0:
			r.block("CURRENT_ONLY")
		case len(r.Current) == 1:
			delta(b.Current[r.Current[0]-1], b.Desired[r.Desired[0]-1], r)
		}
		switch {
		case len(r.Issues) > 0:
			r.Action = "review"
			report.Blocked++
			slices.Sort(r.Issues)
		case len(r.Current) == 0:
			r.Action = "create"
			report.Created++
			r.ClientAction = "refresh_profile"
		case len(r.Fields) > 0:
			r.Action = "update"
			report.Changed++
			for _, field := range r.Fields {
				switch field {
				case "leases", "plan", "rights", "denied", "status":
					r.ClientAction = "refresh_profile"
				}
			}
		default:
			r.Action = "unchanged"
			report.Unchanged++
		}
	}
	if report.Blocked == 0 {
		var err error
		report.CurrentDigest, err = digest(b.Current)
		if err != nil {
			return Report{}, err
		}
		report.DesiredDigest, err = digest(b.Desired)
		if err != nil {
			return Report{}, err
		}
	}
	return report, nil
}
