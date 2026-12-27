// Code generated from packages/contract/native_gre_paths.go. DO NOT EDIT.

package nativegre

// These endpoints are separate from the proxy-over-GRE control protocol.
// All requests use POST on the panel-authenticated agent connection.
const (
	NativeGREPreparePath = "/gre/native/prepare"
	NativeGREProbePath   = "/gre/native/probe"
	NativeGRECommitPath  = "/gre/native/commit"
	NativeGRERevokePath  = "/gre/native/revoke"
)
