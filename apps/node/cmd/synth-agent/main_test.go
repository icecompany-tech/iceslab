package main

import "testing"

func TestSynthAWGAbsentMarker(t *testing.T) {
	if !synthAWGAbsent() {
		t.Fatal("synthetic xray-only agent must advertise absent AWG")
	}
}
