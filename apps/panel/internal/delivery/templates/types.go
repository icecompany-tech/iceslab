// Package templates reads the operator's subscription template catalog and history.
package templates

//go:generate node ../../../../../packages/shared/node_modules/tsx/dist/cli.mjs generate-defaults.ts

type Check struct {
	OK *bool `json:"ok"`
}
type Template struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	Name            string `json:"name"`
	Body            string `json:"body"`
	IsDefault       bool   `json:"isDefault"`
	UpdatedAt       string `json:"updatedAt"`
	IsBuiltIn       bool   `json:"isBuiltIn"`
	CurrentRevision int64  `json:"currentRevision"`
	LastCheck       *Check `json:"lastCheck"`
}
type Document struct {
	Name      string `json:"name"`
	Body      string `json:"body"`
	IsBuiltIn bool   `json:"isBuiltIn"`
}
type Actor struct {
	Type string `json:"type"`
	Name string `json:"name"`
}
type Revision struct {
	Number       int64  `json:"revision"`
	CreatedAt    string `json:"createdAt"`
	Kind         string `json:"kind"`
	Actor        *Actor `json:"actor"`
	RestoredFrom *int32 `json:"restoredFrom"`
	IsBuiltIn    bool   `json:"isBuiltIn"`
}
type History struct {
	CurrentRevision int64      `json:"currentRevision"`
	Revisions       []Revision `json:"revisions"`
	NextBefore      *int64     `json:"nextBefore"`
}
type Diff struct {
	CurrentRevision int64    `json:"currentRevision"`
	TargetRevision  int64    `json:"targetRevision"`
	Before          Document `json:"before"`
	After           Document `json:"after"`
}
type missingRevision struct{ current *int64 }

func (*missingRevision) Error() string { return "template revision not found" }
