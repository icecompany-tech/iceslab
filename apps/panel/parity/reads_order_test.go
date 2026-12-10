package parity_test

import (
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type readArrayOrder func([]any)
type readHopPools map[string]map[string]int

// Бк-167 names the fields whose order is not part of the C2 read contract.
// The observed disk order in the Fastify report does not extend this list.
var readSetsByRoute = map[string]map[string]readArrayOrder{
	"GET /api/users":     {"body.users[].groupIds": sortReadArray},
	"GET /api/users/:id": {"body.groupIds": sortReadArray},
	"GET /api/squads": {
		"body.squads[].exitAcl":                sortReadArray,
		"body.squads[].exitAcl[].directionIds": sortReadArray,
		"body.squads[].exitAcl[].exitNodeIds":  sortReadArray,
		"body.squads[].profileIds":             sortReadArray,
		"body.squads[].hostIds":                sortReadArray,
		"body.squads[].policyIds":              sortReadArray,
	},
	"GET /api/squads/:id": {
		"body.exitAcl":                sortReadArray,
		"body.exitAcl[].directionIds": sortReadArray,
		"body.exitAcl[].exitNodeIds":  sortReadArray,
		"body.profileIds":             sortReadArray,
		"body.hostIds":                sortReadArray,
		"body.policyIds":              sortReadArray,
	},
	"GET /api/cascades": {
		"body.cascades[].positions[].nodeIds":  sortReadArray,
		"body.cascades[].directions[].nodeIds": sortReadArray,
	},
	"GET /api/cascades/:id": {
		"body.positions[].nodeIds":  sortReadArray,
		"body.directions[].nodeIds": sortReadArray,
	},
}

func readPassOrder(route string, req *url.URL, pools readHopPools) map[string]readArrayOrder {
	if os.Getenv("READS_STRICT_ORDER") == "1" {
		return nil
	}
	switch route {
	case "GET /api/users/:id/usage":
		if slices.Equal(req.Query()["byNode"], []string{"true"}) {
			return map[string]readArrayOrder{"body.days": func(days []any) {
				sortReadRuns(days, func(day any) string { return readStringField(day, "date") })
			}}
		}
	case "GET /api/cascades/:id/status":
		poolByNode := pools[strings.TrimSuffix(req.Path, "/status")]
		if len(poolByNode) > 0 {
			return map[string]readArrayOrder{"body.hops": func(hops []any) {
				sortReadRuns(hops, func(hop any) string {
					pool, known := poolByNode[readStringField(hop, "nodeId")]
					if !known {
						return ""
					}
					return strconv.Itoa(pool)
				})
			}}
		}
	}
	return readSetsByRoute[route]
}

func readStringField(v any, name string) string {
	row, _ := v.(map[string]any)
	value, _ := row[name].(string)
	return value
}

func sortReadArray(values []any) {
	sort.Slice(values, func(i, j int) bool { return canonical(values[i]) < canonical(values[j]) })
}

func sortReadRuns(values []any, keyOf func(any) string) {
	for i := 0; i < len(values); {
		key := keyOf(values[i])
		end := i + 1
		if key != "" {
			for end < len(values) && keyOf(values[end]) == key {
				end++
			}
			sortReadArray(values[i:end])
		}
		i = end
	}
}

// The status DTO exposes nodeId but no stage key. Its Fastify handler visits
// positions in position order, followed by directions in tag order. A v4 node
// appears once, in its first pool. Legacy hops have an explicit sequence.
func indexReadHopPools(answers []readAnswer) readHopPools {
	out := make(readHopPools)
	for _, a := range answers {
		if a.Route != "GET /api/cascades/:id" || a.Status != 200 {
			continue
		}
		u, err := url.ParseRequestURI(a.URL)
		if err != nil {
			continue
		}
		body, _ := a.Body.(map[string]any)
		positions, _ := body["positions"].([]any)
		if len(positions) == 0 {
			continue
		}
		directions, _ := body["directions"].([]any)
		pools := make(map[string]int)
		for i, v := range slices.Concat(positions, directions) {
			pool, _ := v.(map[string]any)
			nodes, _ := pool["nodeIds"].([]any)
			for _, node := range nodes {
				if id, ok := node.(string); ok && id != "" {
					if _, seen := pools[id]; !seen {
						pools[id] = i
					}
				}
			}
		}
		out[u.Path] = pools
	}
	return out
}

func TestReadPassOrderingContract(t *testing.T) {
	t.Setenv("READS_STRICT_ORDER", "")
	tests := []struct {
		route, path string
		unordered   bool
	}{
		{"GET /api/users", "body.users[].groupIds", true},
		{"GET /api/users/:id", "body.groupIds", true},
		{"GET /api/users/by-username/:username", "body.groupIds", false},
		{"GET /api/squads", "body.squads[].exitAcl[].directionIds", true},
		{"GET /api/squads/:id", "body.exitAcl[].exitNodeIds", true},
		{"GET /api/squads", "body.squads", false},
		{"GET /api/cascades", "body.cascades[].directions[].nodeIds", true},
		{"GET /api/cascades/:id", "body.positions[].nodeIds", true},
		{"GET /api/cascades/:id", "body.hops", false},
	}
	left, right := []any{"b", "a"}, []any{"a", "b"}
	for _, tc := range tests {
		order := readPassOrder(tc.route, &url.URL{}, nil)
		equal := canonical(normalise(left, tc.path, order)) == canonical(normalise(right, tc.path, order))
		if equal != tc.unordered {
			t.Errorf("%s %s: equal=%t, want %t", tc.route, tc.path, equal, tc.unordered)
		}
	}
	t.Setenv("READS_STRICT_ORDER", "1")
	for _, tc := range tests {
		if order := readPassOrder(tc.route, &url.URL{}, nil); len(order) > 0 {
			t.Errorf("strict mode has ordering exceptions for %s", tc.route)
		}
	}
}

func TestReadPassPreservesDateAndHopPoolOrder(t *testing.T) {
	t.Setenv("READS_STRICT_ORDER", "")
	decode := func(s string) any {
		t.Helper()
		body, err := decodeReadBody([]byte(s), "application/json")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	assertOrder := func(route, target string, pools readHopPools, left, right string, want bool) {
		t.Helper()
		u, err := url.ParseRequestURI(target)
		if err != nil {
			t.Fatal(err)
		}
		order := readPassOrder(route, u, pools)
		got := canonical(normalise(decode(left), "body", order)) == canonical(normalise(decode(right), "body", order))
		if got != want {
			t.Errorf("%s: equality=%t, want %t", target, got, want)
		}
	}

	const usage = "GET /api/users/:id/usage"
	const days = `{"days":[{"date":"2026-12-01","nodeId":"a"},{"date":"2026-12-01","nodeId":"b"},{"date":"2026-12-02","nodeId":"c"}]}`
	const sameDate = `{"days":[{"date":"2026-12-01","nodeId":"b"},{"date":"2026-12-01","nodeId":"a"},{"date":"2026-12-02","nodeId":"c"}]}`
	const swapDate = `{"days":[{"date":"2026-12-02","nodeId":"c"},{"date":"2026-12-01","nodeId":"a"},{"date":"2026-12-01","nodeId":"b"}]}`
	assertOrder(usage, "/api/users/u/usage?byNode=true", nil, days, sameDate, true)
	assertOrder(usage, "/api/users/u/usage?byNode=true", nil, days, swapDate, false)
	assertOrder(usage, "/api/users/u/usage?byNode=false", nil, days, sameDate, false)
	assertOrder(usage, "/api/users/u/usage?byNode=true&byNode=false", nil, days, sameDate, false)

	const status = "GET /api/cascades/:id/status"
	pools := indexReadHopPools([]readAnswer{{
		Route: "GET /api/cascades/:id", URL: "/api/cascades/c", Status: 200,
		Body: decode(`{"positions":[{"position":0,"nodeIds":["a","b"]},{"position":1,"nodeIds":["c"]}],"directions":[{"tag":1,"nodeIds":["b","d"]}]}`),
	}})
	const hops = `{"hops":[{"nodeId":"a"},{"nodeId":"b"},{"nodeId":"c"},{"nodeId":"d"}]}`
	const swapInPool = `{"hops":[{"nodeId":"b"},{"nodeId":"a"},{"nodeId":"c"},{"nodeId":"d"}]}`
	const swapStages = `{"hops":[{"nodeId":"a"},{"nodeId":"b"},{"nodeId":"d"},{"nodeId":"c"}]}`
	const splitPool = `{"hops":[{"nodeId":"a"},{"nodeId":"c"},{"nodeId":"b"},{"nodeId":"d"}]}`
	assertOrder(status, "/api/cascades/c/status", pools, hops, swapInPool, true)
	assertOrder(status, "/api/cascades/c/status", pools, hops, swapStages, false)
	assertOrder(status, "/api/cascades/c/status", pools, hops, splitPool, false)
	assertOrder(status, "/api/cascades/c/status", nil, hops, swapInPool, false)

	t.Setenv("READS_STRICT_ORDER", "1")
	assertOrder(usage, "/api/users/u/usage?byNode=true", nil, days, sameDate, false)
	assertOrder(status, "/api/cascades/c/status", pools, hops, swapInPool, false)
}
