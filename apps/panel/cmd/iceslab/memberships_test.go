package main

import (
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan"
)

func TestExplicitMembershipReplacement(t *testing.T) {
	const id = "cccdddee-eeee-4444-aaaa-aaaaaaaaaaa1"
	for _, args := range [][]string{{"memberships", "set", id}, {"memberships", "set", id, "--all", id}, {"memberships", "set", "00000000-0000-0000-0000-000000000000", "--all"}, {"worker", "memberships"}, {"worker", "memberships", "extra"}} {
		if _, err := parseMembership(args); err == nil {
			t.Fatalf("unexpectedly accepted %v", args)
		}
	}
	for _, args := range [][]string{{"memberships", "set", id, id}, {"memberships", "set", id, "--all"}, {"memberships", "migrate"}} {
		if _, err := parseMembership(args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMembershipCutoverRequiresBoundedExplicitList(t *testing.T) {
	cutover, user := uuid.New(), uuid.New()
	base := []string{"memberships", "reconcile-cutover", cutover.String()}
	cmd, err := parseMembership(append(base, user.String()))
	if err != nil || cmd.cutoverID != cutover || len(cmd.cutoverUsers) != 1 || cmd.cutoverUsers[0] != user {
		t.Fatal("valid cutover rejected")
	}
	for _, args := range [][]string{base, append(base, "--all"), {"memberships", "reconcile-cutover", uuid.Nil.String(), user.String()}} {
		if _, err := parseMembership(args); err == nil {
			t.Fatal("cutover without a valid explicit selection was accepted")
		}
	}
	oversized := append([]string(nil), base...)
	for range orphan.MaxCutoverSubscribers + 1 {
		oversized = append(oversized, uuid.NewString())
	}
	if _, err := parseMembership(oversized); err == nil {
		t.Fatal("oversized cutover was accepted")
	}
}
