// Package domain contains infrastructure-independent research domain types.
package domain

// Venue identifies a journal independently from any search provider.
type Venue struct {
	ID           string   `json:"id" yaml:"id"`
	Name         string   `json:"name" yaml:"name"`
	Aliases      []string `json:"aliases,omitempty" yaml:"aliases,omitempty"`
	ISSNs        []string `json:"issns" yaml:"issns"`
	Publisher    string   `json:"publisher" yaml:"publisher"`
	Platforms    []string `json:"platforms" yaml:"platforms"`
	Group        string   `json:"group,omitempty" yaml:"group,omitempty"`
	Indexes      []string `json:"indexes,omitempty" yaml:"indexes,omitempty"` // Source-list matches, not individual article coverage.
	Homepage     string   `json:"homepage,omitempty" yaml:"homepage,omitempty"`
	CoverageNote string   `json:"coverage_note,omitempty" yaml:"coverage_note,omitempty"`
	Target       bool     `json:"target" yaml:"target"`
}
