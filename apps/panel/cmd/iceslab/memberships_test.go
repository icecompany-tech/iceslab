package main

import "testing"

func TestExplicitMembershipReplacement(t *testing.T) {
	const id = "cccdddee-eeee-4444-aaaa-aaaaaaaaaaa1"
	for _, args := range [][]string{{"memberships", "set", id}, {"memberships", "set", id, "--all", id}, {"memberships", "set", "00000000-0000-0000-0000-000000000000", "--all"}, {"worker", "memberships", "extra"}} {
		if _, err := parseMembership(args); err == nil {
			t.Fatalf("unexpectedly accepted %v", args)
		}
	}
	for _, args := range [][]string{{"memberships", "set", id, id}, {"memberships", "set", id, "--all"}, {"worker", "memberships"}, {"memberships", "migrate"}} {
		if _, err := parseMembership(args); err != nil {
			t.Fatal(err)
		}
	}
}
