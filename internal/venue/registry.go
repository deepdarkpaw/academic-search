// Package venue loads and resolves target research venues by ID, name, alias, or ISSN.
package venue

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"

	"academic-search/configs"
	"academic-search/internal/domain"

	"gopkg.in/yaml.v3"
)

// Registry is an immutable in-memory index of venues.
type Registry struct {
	byID   map[string]domain.Venue
	byKey  map[string]string // normalized name/alias/issn/id lookup key -> venue id
	sorted []string
}

type venuesFile struct {
	Venues []domain.Venue `yaml:"venues"`
}

// Load reads a custom venues YAML document, or the embedded catalog when path is empty.
// Unknown fields and trailing YAML documents are rejected.
func Load(path string) (*Registry, error) {
	if path == "" {
		return decode(configs.Venues())
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open venues: %w", err)
	}
	defer f.Close()
	return decode(f)
}

func decode(reader io.Reader) (*Registry, error) {
	dec := yaml.NewDecoder(reader)
	dec.KnownFields(true)

	var doc venuesFile
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode venues: %w", err)
	}

	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("decode venues: trailing yaml document")
		}
		return nil, fmt.Errorf("decode venues: %w", err)
	}
	return New(doc.Venues)
}

// New validates venues and builds lookup indexes.
func New(venues []domain.Venue) (*Registry, error) {
	if len(venues) == 0 {
		return nil, errors.New("venues: empty list")
	}

	reg := &Registry{
		byID:  make(map[string]domain.Venue, len(venues)),
		byKey: make(map[string]string),
	}

	for i, raw := range venues {
		v, err := normalizeVenue(raw)
		if err != nil {
			return nil, fmt.Errorf("venues[%d]: %w", i, err)
		}
		if _, exists := reg.byID[v.ID]; exists {
			return nil, fmt.Errorf("venues: duplicate id %q", v.ID)
		}
		if err := reg.indexVenue(v); err != nil {
			return nil, err
		}
		reg.byID[v.ID] = v
	}

	reg.sorted = make([]string, 0, len(reg.byID))
	for id := range reg.byID {
		reg.sorted = append(reg.sorted, id)
	}
	sort.Strings(reg.sorted)
	return reg, nil
}

// List returns venues sorted by ID as defensive copies.
func (r *Registry) List() []domain.Venue {
	return r.Find("")
}

// Find looks up a catalog entry or, for incomplete names, returns matching
// titles in ID order. Paper searches use Resolve, never substring matching.
func (r *Registry) Find(query string) []domain.Venue {
	if r == nil {
		return nil
	}
	query = strings.TrimSpace(query)
	var matches map[string]bool
	if query != "" {
		if v, ok := r.Resolve(query); ok {
			return []domain.Venue{v}
		}
		query = strings.ToLower(query)
		matches = make(map[string]bool)
		for key, id := range r.byKey {
			if strings.Contains(strings.ToLower(key), query) {
				matches[id] = true
			}
		}
	}
	size := len(r.sorted)
	if matches != nil {
		size = len(matches)
	}
	out := make([]domain.Venue, 0, size)
	for _, id := range r.sorted {
		if matches == nil || matches[id] {
			out = append(out, cloneVenue(r.byID[id]))
		}
	}
	return out
}

// Get returns a defensive copy of the venue with the given ID.
func (r *Registry) Get(id string) (domain.Venue, bool) {
	if r == nil {
		return domain.Venue{}, false
	}
	v, ok := r.byID[id]
	if !ok {
		return domain.Venue{}, false
	}
	return cloneVenue(v), true
}

// Resolve matches an ID, canonical name, alias, or ISSN (with or without hyphen).
// Name and alias matching is case-insensitive and trims surrounding whitespace.
// No fuzzy matching is performed.
func (r *Registry) Resolve(value string) (domain.Venue, bool) {
	if r == nil {
		return domain.Venue{}, false
	}
	key := strings.TrimSpace(value)
	if key == "" {
		return domain.Venue{}, false
	}

	if id, ok := r.byKey[key]; ok {
		return cloneVenue(r.byID[id]), true
	}
	if id, ok := r.byKey[strings.ToLower(key)]; ok {
		return cloneVenue(r.byID[id]), true
	}
	if issn, ok := NormalizeISSN(key); ok {
		if id, ok := r.byKey[issn]; ok {
			return cloneVenue(r.byID[id]), true
		}
		compact := strings.ReplaceAll(issn, "-", "")
		if id, ok := r.byKey[compact]; ok {
			return cloneVenue(r.byID[id]), true
		}
	}
	return domain.Venue{}, false
}

func normalizeVenue(raw domain.Venue) (domain.Venue, error) {
	id := strings.TrimSpace(raw.ID)
	name := strings.TrimSpace(raw.Name)
	publisher := strings.TrimSpace(raw.Publisher)
	homepage := strings.TrimSpace(raw.Homepage)
	if homepage != "" {
		u, err := url.Parse(homepage)
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return domain.Venue{}, errors.New("homepage must be an HTTP(S) URL without credentials")
		}
	}

	if id == "" {
		return domain.Venue{}, errors.New("empty id")
	}
	if name == "" {
		return domain.Venue{}, errors.New("empty name")
	}
	if publisher == "" {
		return domain.Venue{}, errors.New("empty publisher")
	}
	if len(raw.ISSNs) == 0 {
		return domain.Venue{}, errors.New("no issns")
	}
	if len(raw.Platforms) == 0 {
		return domain.Venue{}, errors.New("no platforms")
	}

	issns := make([]string, 0, len(raw.ISSNs))
	seenISSN := make(map[string]struct{}, len(raw.ISSNs))
	for _, rawISSN := range raw.ISSNs {
		issn, ok := NormalizeISSN(rawISSN)
		if !ok {
			return domain.Venue{}, fmt.Errorf("invalid issn %q", rawISSN)
		}
		if _, dup := seenISSN[issn]; dup {
			return domain.Venue{}, fmt.Errorf("duplicate issn %q on venue", issn)
		}
		seenISSN[issn] = struct{}{}
		issns = append(issns, issn)
	}

	aliases := make([]string, 0, len(raw.Aliases))
	seenAlias := make(map[string]struct{}, len(raw.Aliases))
	for _, alias := range raw.Aliases {
		a := strings.TrimSpace(alias)
		if a == "" {
			return domain.Venue{}, errors.New("empty alias")
		}
		key := strings.ToLower(a)
		if key == strings.ToLower(name) {
			return domain.Venue{}, fmt.Errorf("alias %q duplicates name", a)
		}
		if _, dup := seenAlias[key]; dup {
			return domain.Venue{}, fmt.Errorf("duplicate alias %q on venue", a)
		}
		seenAlias[key] = struct{}{}
		aliases = append(aliases, a)
	}

	platforms := make([]string, 0, len(raw.Platforms))
	seenPlatform := make(map[string]struct{}, len(raw.Platforms))
	for _, platform := range raw.Platforms {
		p := strings.TrimSpace(platform)
		if p == "" {
			return domain.Venue{}, errors.New("empty platform")
		}
		if _, dup := seenPlatform[p]; dup {
			return domain.Venue{}, fmt.Errorf("duplicate platform %q on venue", p)
		}
		seenPlatform[p] = struct{}{}
		platforms = append(platforms, p)
	}

	var indexes []string
	for _, value := range raw.Indexes {
		index := strings.ToLower(strings.TrimSpace(value))
		if index != "scie" && index != "ei" {
			return domain.Venue{}, fmt.Errorf("unknown journal index %q; use scie or ei", value)
		}
		if slices.Contains(indexes, index) {
			return domain.Venue{}, fmt.Errorf("duplicate journal index %q", index)
		}
		indexes = append(indexes, index)
	}

	return domain.Venue{
		ID:           id,
		Name:         name,
		Aliases:      aliases,
		ISSNs:        issns,
		Publisher:    publisher,
		Platforms:    platforms,
		Group:        strings.TrimSpace(raw.Group),
		Indexes:      indexes,
		Homepage:     homepage,
		CoverageNote: strings.TrimSpace(raw.CoverageNote),
		Target:       raw.Target,
	}, nil
}

func (r *Registry) indexVenue(v domain.Venue) error {
	// Exact ID keys.
	if err := r.putKey(v.ID, v.ID); err != nil {
		return err
	}
	// Case-insensitive name/alias keys.
	if err := r.putKey(strings.ToLower(v.Name), v.ID); err != nil {
		return fmt.Errorf("venues: duplicate name/alias %q", v.Name)
	}
	for _, alias := range v.Aliases {
		if err := r.putKey(strings.ToLower(alias), v.ID); err != nil {
			return fmt.Errorf("venues: duplicate name/alias %q", alias)
		}
	}
	// ISSN keys in hyphenated and compact forms.
	for _, issn := range v.ISSNs {
		if err := r.putKey(issn, v.ID); err != nil {
			return fmt.Errorf("venues: duplicate issn %q", issn)
		}
		compact := strings.ReplaceAll(issn, "-", "")
		if err := r.putKey(compact, v.ID); err != nil {
			return fmt.Errorf("venues: duplicate issn %q", issn)
		}
	}
	return nil
}

func (r *Registry) putKey(key, id string) error {
	if key == "" {
		return errors.New("venues: empty lookup key")
	}
	if existing, ok := r.byKey[key]; ok && existing != id {
		return fmt.Errorf("venues: lookup key %q already maps to %q", key, existing)
	}
	r.byKey[key] = id
	return nil
}

func cloneVenue(v domain.Venue) domain.Venue {
	out := v
	out.Aliases = slices.Clone(v.Aliases)
	out.ISSNs = slices.Clone(v.ISSNs)
	out.Platforms = slices.Clone(v.Platforms)
	out.Indexes = slices.Clone(v.Indexes)
	return out
}
