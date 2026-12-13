package jstage

import (
	"encoding/xml"
	"html"
	"net/url"
	"strings"
	"time"

	"academic-search/internal/domain"
	"academic-search/internal/provider"
	"academic-search/internal/venue"
)

type feed struct {
	XMLName xml.Name `xml:"http://www.w3.org/2005/Atom feed"`
	Result  struct {
		Status string `xml:"status"`
	} `xml:"result"`
	Total   int64   `xml:"totalResults"`
	Start   int     `xml:"startIndex"`
	Entries []entry `xml:"entry"`
}

type bilingual struct {
	Japanese string `xml:"ja"`
	English  string `xml:"en"`
}

type entry struct {
	ID     string    `xml:"id"`
	Title  bilingual `xml:"article_title"`
	Link   bilingual `xml:"article_link"`
	Author struct {
		Japanese []string `xml:"ja>name"`
		English  []string `xml:"en>name"`
	} `xml:"author"`
	ISSN  string `xml:"issn"`
	EISSN string `xml:"eIssn"`
	DOI   string `xml:"doi"`
	Year  int    `xml:"pubyear"`
}

func matchJournal(e entry, issn string) bool {
	if issn == "" {
		return true
	}
	print, _ := venue.NormalizeISSN(e.ISSN)
	online, _ := venue.NormalizeISSN(e.EISSN)
	return issn == print || issn == online
}

func matchAuthors(e entry, authors []string) bool {
	// The first author was filtered upstream; match any additional authors
	// against each bilingual name list, without mixing different names.
	for i := 1; i < len(authors); i++ {
		want := strings.ToLower(strings.Join(strings.Fields(authors[i]), " "))
		found := false
		for _, names := range [][]string{e.Author.Japanese, e.Author.English} {
			for _, name := range names {
				if strings.Contains(strings.ToLower(strings.Join(strings.Fields(name), " ")), want) {
					found = true
					break
				}
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func localized(pair bilingual, japanese bool) string {
	first, second := pair.English, pair.Japanese
	if japanese {
		first, second = second, first
	}
	if s := strings.TrimSpace(first); s != "" {
		return s
	}
	return strings.TrimSpace(second)
}

func mapWork(e entry, japanese bool, at time.Time) domain.Work {
	title := strings.Join(strings.Fields(html.UnescapeString(localized(e.Title, japanese))), " ")
	if title == "" {
		return domain.Work{}
	}
	w := domain.Work{Title: title, Year: e.Year, VenueISSNs: []string{e.ISSN, e.EISSN}}
	var landing, path string
	for _, raw := range []string{localized(e.Link, japanese), e.ID} {
		u, err := url.Parse(raw)
		if err == nil && u.Scheme == "https" && u.Host == "www.jstage.jst.go.jp" && u.User == nil && strings.HasPrefix(u.Path, "/article/") {
			landing, path = raw, u.Path
			if prefix, _, ok := strings.Cut(path, "/_article"); ok {
				path = prefix
			}
			break
		}
	}
	if doi, ok := domain.NormalizeDOI(e.DOI); ok {
		w.DOI, w.ID = doi, "doi:"+doi
	} else if path != "" {
		w.ID = "jstage:" + path
	}
	names, alternate := e.Author.English, e.Author.Japanese
	if japanese {
		names, alternate = alternate, names
	}
	if len(names) == 0 {
		names = alternate
	}
	for _, name := range names {
		if n := strings.Join(strings.Fields(name), " "); n != "" {
			w.Authors = append(w.Authors, domain.Author{Name: n})
		}
	}
	if path != "" {
		w.ExternalIDs = map[domain.Provider]string{domain.ProviderJStage: path}
	}
	rights := domain.RightsStatus{Access: domain.AccessUnknown}
	id := path
	if id == "" {
		id = w.DOI
	}
	provider.RecordMetadata(&w, domain.ProviderRecord{Provider: domain.ProviderJStage, OriginalID: id, SourceURL: landing, Rights: rights, RetrievedAt: at})
	if landing != "" {
		w.FullTextCandidates = []domain.FullTextCandidate{{Provider: domain.ProviderJStage, LandingPageURL: landing,
			Version: domain.VersionPublished, ArtifactKind: domain.ArtifactLanding, Rights: rights, Auth: domain.AuthNone, Confidence: 0.8}}
	}
	return w
}
