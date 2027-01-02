package awgports

// RouterGrant includes the exact successful observation so a later read
// cannot substitute a different installation, even for the same port.
type RouterGrant struct {
	Application
	Transcript [32]byte
}
