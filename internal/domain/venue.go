// Package domain contains infrastructure-independent research domain types.
package domain

// Venue identifies a journal independently from any search provider.
type Venue struct {
	ID        string   `json:"id" yaml:"id"`
	Name      string   `json:"name" yaml:"name"`
	Aliases   []string `json:"aliases,omitempty" yaml:"aliases,omitempty"`
	ISSNs     []string `json:"issns" yaml:"issns"`
	Publisher string   `json:"publisher" yaml:"publisher"`
	Platforms []string `json:"platforms" yaml:"platforms"`
	Target    bool     `json:"target" yaml:"target"`
}
