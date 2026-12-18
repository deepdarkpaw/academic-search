package doaj

import (
	"encoding/hex"
	"net/url"
	"strconv"
	"strings"
	"time"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
)

type record struct {
	ID      string `json:"id"`
	BibJSON struct {
		Title    string `json:"title"`
		Abstract string `json:"abstract"`
		Year     string `json:"year"`
		Journal  struct {
			Title string   `json:"title"`
			ISSNs []string `json:"issns"`
		} `json:"journal"`
		Identifiers []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"identifier"`
		Authors []struct {
			Name string `json:"name"`
		} `json:"author"`
		Links []struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"link"`
	} `json:"bibjson"`
}

func isRecordID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func mapWork(r record, at time.Time) domain.Work {
	b := r.BibJSON
	if !isRecordID(r.ID) || strings.TrimSpace(b.Title) == "" {
		return domain.Work{}
	}
	year, _ := strconv.Atoi(b.Year)
	w := domain.Work{
		ID: "doaj:" + r.ID, Title: strings.TrimSpace(b.Title), Abstract: strings.TrimSpace(b.Abstract), Year: year,
		VenueISSNs: b.Journal.ISSNs, VenueName: b.Journal.Title,
		ExternalIDs: map[domain.Provider]string{domain.ProviderDOAJ: r.ID},
	}
	for _, item := range b.Identifiers {
		switch strings.ToLower(item.Type) {
		case "doi":
			if doi, ok := domain.NormalizeDOI(item.ID); ok {
				w.DOI, w.ID = doi, "doi:"+doi
			}
		case "pissn", "eissn", "issn":
			// The individual article endpoint omits journal.issns.
			w.VenueISSNs = append(w.VenueISSNs, item.ID)
		}
	}
	for _, author := range b.Authors {
		if name := strings.TrimSpace(author.Name); name != "" {
			w.Authors = append(w.Authors, domain.Author{Name: name})
		}
	}
	rights := domain.RightsStatus{Access: domain.AccessFreeToRead, Evidence: "DOAJ article metadata", VerifiedAt: at}
	source := "https://doaj.org/article/" + r.ID
	provider.RecordMetadata(&w, domain.ProviderRecord{Provider: domain.ProviderDOAJ, OriginalID: r.ID, RetrievedAt: at, Rights: rights, SourceURL: source})
	for _, link := range b.Links {
		if !strings.EqualFold(link.Type, "fulltext") {
			continue
		}
		u, err := url.Parse(strings.TrimSpace(link.URL))
		if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		// Most DOAJ fulltext links point to HTML articles. The public PDF
		// resolver can check the actual response; don't assume a PDF or CC grant.
		w.FullTextCandidates = append(w.FullTextCandidates, domain.FullTextCandidate{
			Provider: domain.ProviderDOAJ, LandingPageURL: u.String(), ArtifactKind: domain.ArtifactLanding,
			Rights: rights, Version: domain.VersionPublished, Auth: domain.AuthNone, Confidence: 0.75,
		})
	}
	return w
}
