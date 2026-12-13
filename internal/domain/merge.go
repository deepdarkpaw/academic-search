package domain

import (
	"strings"
	"time"
	"unicode"
)

// SameWork reports whether a and b conservatively refer to the same paper.
//
// Precedence:
//  1. When both have a valid DOI, only equal DOIs match; differing DOIs never fall through.
//  2. Otherwise any shared non-empty ExternalID for the same provider matches.
//  3. Otherwise both DOIs must be empty/invalid, titles equal after normalization,
//     years both non-zero and equal, and first-author normalized names both non-empty and equal.
func SameWork(a, b Work) bool {
	aDOI, aOK := NormalizeDOI(a.DOI)
	bDOI, bOK := NormalizeDOI(b.DOI)
	if aOK && bOK {
		return aDOI == bDOI
	}

	if shareExternalID(a.ExternalIDs, b.ExternalIDs) {
		return true
	}

	if aOK || bOK {
		// One side has a valid DOI and IDs did not match: do not use title fallback.
		return false
	}

	aTitle := normalizeText(a.Title)
	bTitle := normalizeText(b.Title)
	if aTitle == "" || aTitle != bTitle {
		return false
	}
	if a.Year == 0 || b.Year == 0 || a.Year != b.Year {
		return false
	}
	aAuthor := firstAuthorNormalized(a.Authors)
	bAuthor := firstAuthorNormalized(b.Authors)
	if aAuthor == "" || bAuthor == "" || aAuthor != bAuthor {
		return false
	}
	return true
}

// MergeWork merges incoming into primary using deterministic field-quality rules.
// Neither input is modified. The result is always a deep copy.
//
// When both sides carry different valid DOIs the primary DOI is kept; callers
// that want mutual exclusion should use MergeWorks, which will not group them.
func MergeWork(primary, incoming Work) Work {
	out := Work{
		ID:            pickID(primary, incoming),
		DOI:           pickDOI(primary.DOI, incoming.DOI),
		Title:         pickTitle(primary.Title, incoming.Title),
		Authors:       pickAuthors(primary.Authors, incoming.Authors),
		Abstract:      pickAbstract(primary.Abstract, incoming.Abstract),
		Year:          pickYear(primary.Year, incoming.Year),
		VenueID:       pickVenueID(primary.VenueID, incoming.VenueID),
		CitationCount: maxInt64(primary.CitationCount, incoming.CitationCount),
	}

	out.ExternalIDs = mergeExternalIDs(primary.ExternalIDs, incoming.ExternalIDs)
	out.ProviderRecords = mergeProviderRecords(primary.ProviderRecords, incoming.ProviderRecords)
	out.FullTextCandidates = mergeFullTextCandidates(primary.FullTextCandidates, incoming.FullTextCandidates)
	out.Provenance = mergeProvenance(primary.Provenance, incoming.Provenance)

	if out.ID == "" {
		if doi, ok := NormalizeDOI(out.DOI); ok {
			out.ID = "doi:" + doi
		}
	}
	return out
}

// MergeWorks groups works that SameWork considers identical and merges each group.
// Groups are emitted in first-seen order of their primary member.
func MergeWorks(works []Work) []Work {
	merged, _ := MergeWorkGroups(works)
	return merged
}

// MergeWorkGroups also returns the merged index of each input, so ranking and
// pagination can retain each source's contribution without duplicating SameWork.
func MergeWorkGroups(works []Work) ([]Work, []int) {
	if len(works) == 0 {
		return nil, nil
	}
	groups := make([]Work, 0, len(works))
	indices := make([]int, len(works))
	byDOI := make(map[string]int)
	var withoutDOI []int
	for i, w := range works {
		doi, valid := NormalizeDOI(w.DOI)
		index, matched := byDOI[doi]
		if !valid {
			for j := range groups {
				if SameWork(groups[j], w) {
					index, matched = j, true
					break
				}
			}
		} else if !matched {
			// Different valid DOIs cannot match, but an external ID may join
			// an earlier record that had no DOI.
			for _, j := range withoutDOI {
				if SameWork(groups[j], w) {
					index, matched = j, true
					break
				}
			}
		}
		if matched {
			groups[index] = MergeWork(groups[index], w)
		} else {
			index = len(groups)
			groups = append(groups, MergeWork(w, Work{}))
			if !valid {
				withoutDOI = append(withoutDOI, index)
			}
		}
		if valid {
			byDOI[doi] = index
		}
		indices[i] = index
	}
	return groups, indices
}

func shareExternalID(a, b map[Provider]string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for provider, idA := range a {
		if idA == "" {
			continue
		}
		if idB, ok := b[provider]; ok && idB != "" && idA == idB {
			return true
		}
	}
	return false
}

func firstAuthorNormalized(authors []Author) string {
	if len(authors) == 0 {
		return ""
	}
	return normalizeText(authorDisplayName(authors[0]))
}

func authorDisplayName(a Author) string {
	if strings.TrimSpace(a.Name) != "" {
		return a.Name
	}
	parts := make([]string, 0, 2)
	if g := strings.TrimSpace(a.Given); g != "" {
		parts = append(parts, g)
	}
	if f := strings.TrimSpace(a.Family); f != "" {
		parts = append(parts, f)
	}
	return strings.Join(parts, " ")
}

// normalizeText lowercases Unicode letters, maps punctuation to spaces, and collapses whitespace.
func normalizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(unicode.ToLower(r))
			prevSpace = false
		case unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r):
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
		default:
			// Drop control and other non-text runes without introducing spaces twice.
			if !prevSpace && b.Len() > 0 {
				b.WriteByte(' ')
				prevSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func pickID(primary, incoming Work) string {
	if strings.TrimSpace(primary.ID) != "" {
		return primary.ID
	}
	return strings.TrimSpace(incoming.ID)
}

func pickDOI(primary, incoming string) string {
	p, pOK := NormalizeDOI(primary)
	if pOK {
		return p
	}
	i, iOK := NormalizeDOI(incoming)
	if iOK {
		return i
	}
	// Prefer a non-empty raw primary value for diagnostics when neither validates.
	if strings.TrimSpace(primary) != "" {
		return strings.TrimSpace(primary)
	}
	return strings.TrimSpace(incoming)
}

func pickTitle(primary, incoming string) string {
	p := strings.TrimSpace(primary)
	i := strings.TrimSpace(incoming)
	if p == "" {
		return i
	}
	if i == "" {
		return p
	}
	pn := normalizeText(p)
	in := normalizeText(i)
	if len([]rune(in)) > len([]rune(pn)) {
		return i
	}
	return p
}

func pickAuthors(primary, incoming []Author) []Author {
	pScore := countNonEmptyAuthors(primary)
	iScore := countNonEmptyAuthors(incoming)
	if iScore > pScore {
		return cloneAuthors(incoming)
	}
	if pScore > 0 || len(primary) > 0 {
		return cloneAuthors(primary)
	}
	return cloneAuthors(incoming)
}

func countNonEmptyAuthors(authors []Author) int {
	n := 0
	for _, a := range authors {
		if normalizeText(authorDisplayName(a)) != "" {
			n++
		}
	}
	return n
}

func pickAbstract(primary, incoming string) string {
	p := strings.TrimSpace(primary)
	i := strings.TrimSpace(incoming)
	if len([]rune(i)) > len([]rune(p)) {
		return i
	}
	if p != "" {
		return p
	}
	return i
}

func pickYear(primary, incoming int) int {
	if primary != 0 {
		return primary
	}
	return incoming
}

func pickVenueID(primary, incoming string) string {
	if strings.TrimSpace(primary) != "" {
		return primary
	}
	return strings.TrimSpace(incoming)
}

func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func mergeExternalIDs(primary, incoming map[Provider]string) map[Provider]string {
	if len(primary) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make(map[Provider]string, len(primary)+len(incoming))
	for k, v := range primary {
		if v == "" {
			continue
		}
		out[k] = v
	}
	for k, v := range incoming {
		if v == "" {
			continue
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeProviderRecords(primary, incoming []ProviderRecord) []ProviderRecord {
	if len(primary) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make([]ProviderRecord, 0, len(primary)+len(incoming))
	seen := make(map[string]struct{}, len(primary)+len(incoming))
	appendUnique := func(list []ProviderRecord) {
		for _, r := range list {
			key := providerRecordKey(r)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, cloneProviderRecord(r))
		}
	}
	appendUnique(primary)
	appendUnique(incoming)
	if len(out) == 0 {
		return nil
	}
	return out
}

func providerRecordKey(r ProviderRecord) string {
	return string(r.Provider) + "\x00" + r.OriginalID
}

func mergeFullTextCandidates(primary, incoming []FullTextCandidate) []FullTextCandidate {
	if len(primary) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make([]FullTextCandidate, 0, len(primary)+len(incoming))
	seen := make(map[string]struct{}, len(primary)+len(incoming))
	appendUnique := func(list []FullTextCandidate) {
		for _, c := range list {
			key := fullTextCandidateKey(c)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, cloneFullTextCandidate(c))
		}
	}
	appendUnique(primary)
	appendUnique(incoming)
	if len(out) == 0 {
		return nil
	}
	return out
}

func fullTextCandidateKey(c FullTextCandidate) string {
	return string(c.Provider) + "\x00" + c.URL + "\x00" + c.LandingPageURL
}

func mergeProvenance(primary, incoming map[string][]FieldSource) map[string][]FieldSource {
	if len(primary) == 0 && len(incoming) == 0 {
		return nil
	}
	// Collect all field keys from both maps so non-selected fields still keep provenance.
	keys := make(map[string]struct{}, len(primary)+len(incoming))
	for k := range primary {
		keys[k] = struct{}{}
	}
	for k := range incoming {
		keys[k] = struct{}{}
	}
	out := make(map[string][]FieldSource, len(keys))
	for k := range keys {
		merged := mergeFieldSources(primary[k], incoming[k])
		if len(merged) > 0 {
			out[k] = merged
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mergeFieldSources(primary, incoming []FieldSource) []FieldSource {
	if len(primary) == 0 && len(incoming) == 0 {
		return nil
	}
	out := make([]FieldSource, 0, len(primary)+len(incoming))
	seen := make(map[string]struct{}, len(primary)+len(incoming))
	appendUnique := func(list []FieldSource) {
		for _, fs := range list {
			key := fieldSourceKey(fs)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, cloneFieldSource(fs))
		}
	}
	appendUnique(primary)
	appendUnique(incoming)
	if len(out) == 0 {
		return nil
	}
	return out
}

func fieldSourceKey(fs FieldSource) string {
	return string(fs.Provider) + "\x00" + fs.RecordID + "\x00" + fs.SourceURL + "\x00" + fs.RetrievedAt.UTC().Format(time.RFC3339Nano)
}

func cloneAuthors(in []Author) []Author {
	if len(in) == 0 {
		return nil
	}
	out := make([]Author, len(in))
	copy(out, in)
	return out
}

func cloneProviderRecord(r ProviderRecord) ProviderRecord {
	return ProviderRecord{
		Provider:    r.Provider,
		OriginalID:  r.OriginalID,
		SourceURL:   r.SourceURL,
		RetrievedAt: r.RetrievedAt,
		Rights:      r.Rights,
	}
}

func cloneFullTextCandidate(c FullTextCandidate) FullTextCandidate {
	out := FullTextCandidate{
		Provider:       c.Provider,
		URL:            c.URL,
		LandingPageURL: c.LandingPageURL,
		Version:        c.Version,
		Rights:         c.Rights,
		Auth:           c.Auth,
		ArtifactKind:   c.ArtifactKind,
		Confidence:     c.Confidence,
		MIMEType:       c.MIMEType,
	}
	if len(c.RequiredAuth) > 0 {
		out.RequiredAuth = append([]AuthRequirement(nil), c.RequiredAuth...)
	}
	return out
}

func cloneFieldSource(fs FieldSource) FieldSource {
	return FieldSource{
		Provider:    fs.Provider,
		RecordID:    fs.RecordID,
		SourceURL:   fs.SourceURL,
		RetrievedAt: fs.RetrievedAt,
		Confidence:  fs.Confidence,
	}
}
