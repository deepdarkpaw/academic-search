package domain

import (
	"strings"
	"time"
)

// Provider identifies an upstream metadata or full-text source.
type Provider string

const (
	ProviderCrossref      Provider = "crossref"
	ProviderOpenAlex      Provider = "openalex"
	ProviderUnpaywall     Provider = "unpaywall"
	ProviderIEEE          Provider = "ieee"
	ProviderArXiv         Provider = "arxiv"
	ProviderOptica        Provider = "optica"
	ProviderCambridge     Provider = "cambridge"
	ProviderOpticsJournal Provider = "opticsjournal"
	ProviderHPLPB         Provider = "hplpb"
	ProviderSciEngine     Provider = "sciengine"
	ProviderWOS           Provider = "wos"
	ProviderSpringer      Provider = "springer"
	ProviderScienceDirect Provider = "sciencedirect"
	ProviderDOAJ          Provider = "doaj"
	ProviderJStage        Provider = "jstage"
	ProviderDOI           Provider = "doi.org" // Canonical resolver, not a metadata search source.
)

// Author is a normalized paper author.
type Author struct {
	Name   string `json:"name"`
	Given  string `json:"given,omitempty"`
	Family string `json:"family,omitempty"`
	ORCID  string `json:"orcid,omitempty"`
}

// FieldSource records where a selected field value came from.
type FieldSource struct {
	Provider    Provider  `json:"provider"`
	RecordID    string    `json:"record_id,omitempty"`
	SourceURL   string    `json:"source_url,omitempty"`
	RetrievedAt time.Time `json:"retrieved_at"`
	Confidence  float64   `json:"confidence,omitempty"`
}

// AccessCategory describes why a full-text resource may be accessed.
type AccessCategory string

const (
	AccessUnknown      AccessCategory = "unknown"
	AccessOpenLicense  AccessCategory = "open_license"
	AccessFreeToRead   AccessCategory = "free_to_read"
	AccessOfficialAPI  AccessCategory = "official_api"
	AccessSubscription AccessCategory = "subscription"
	AccessLandingPage  AccessCategory = "landing_page"
)

// AuthRequirement describes credentials needed for a candidate.
type AuthRequirement string

const (
	AuthNone             AuthRequirement = "none"
	AuthAPIKey           AuthRequirement = "api_key"
	AuthToken            AuthRequirement = "token"
	AuthCookie           AuthRequirement = "cookie"
	AuthInstitutionToken AuthRequirement = "institution_token"
)

// ArtifactKind identifies the payload a full-text candidate would return.
type ArtifactKind string

const (
	ArtifactUnknown ArtifactKind = ""
	ArtifactPDF     ArtifactKind = "pdf"
	ArtifactJATS    ArtifactKind = "jats"
	ArtifactXML     ArtifactKind = "xml"
	ArtifactHTML    ArtifactKind = "html"
	ArtifactLanding ArtifactKind = "landing_page"
)

// RightsStatus is auditable access and license evidence.
type RightsStatus struct {
	Access     AccessCategory `json:"access"`
	License    string         `json:"license,omitempty"`
	LicenseURL string         `json:"license_url,omitempty"`
	Evidence   string         `json:"evidence,omitempty"`
	VerifiedAt time.Time      `json:"verified_at,omitempty"`
}

// ProviderRecord preserves the identity and rights reported by one source.
type ProviderRecord struct {
	Provider    Provider     `json:"provider"`
	OriginalID  string       `json:"original_id"`
	SourceURL   string       `json:"source_url,omitempty"`
	RetrievedAt time.Time    `json:"retrieved_at"`
	Rights      RightsStatus `json:"rights"`
}

// FullTextVersion identifies the publication stage of a candidate.
type FullTextVersion string

const (
	VersionPublished FullTextVersion = "published"
	VersionAccepted  FullTextVersion = "accepted"
	VersionPreprint  FullTextVersion = "preprint"
	VersionUnknown   FullTextVersion = "unknown"
)

// FullTextCandidate is a potential legal full-text location.
type FullTextCandidate struct {
	Provider       Provider          `json:"provider"`
	URL            string            `json:"url,omitempty"`
	LandingPageURL string            `json:"landing_page_url,omitempty"`
	Version        FullTextVersion   `json:"version"`
	Rights         RightsStatus      `json:"rights"`
	Auth           AuthRequirement   `json:"auth"`
	RequiredAuth   []AuthRequirement `json:"required_auth,omitempty"`
	ArtifactKind   ArtifactKind      `json:"artifact_kind,omitempty"`
	Confidence     float64           `json:"confidence"`
	MIMEType       string            `json:"mime_type,omitempty"`
	PDFVerified    bool              `json:"pdf_verified,omitempty"` // Anonymous response began with a PDF header.
}

// EffectiveAuth returns every credential scope the candidate requires.
func (c FullTextCandidate) EffectiveAuth() []AuthRequirement {
	if len(c.RequiredAuth) > 0 {
		out := make([]AuthRequirement, 0, len(c.RequiredAuth))
		for _, auth := range c.RequiredAuth {
			if auth == "" {
				continue
			}
			out = append(out, auth)
		}
		if len(out) > 0 {
			return out
		}
	}
	if c.Auth == "" {
		return []AuthRequirement{AuthNone}
	}
	return []AuthRequirement{c.Auth}
}

// RequiresCredentials reports whether any scoped credential is needed.
func (c FullTextCandidate) RequiresCredentials() bool {
	for _, auth := range c.EffectiveAuth() {
		if auth != AuthNone {
			return true
		}
	}
	return false
}

// ResolvedArtifactKind returns the declared kind, or infers PDF from MIME type.
func (c FullTextCandidate) ResolvedArtifactKind() ArtifactKind {
	switch c.ArtifactKind {
	case ArtifactPDF, ArtifactJATS, ArtifactXML, ArtifactHTML, ArtifactLanding:
		return c.ArtifactKind
	}
	switch strings.ToLower(strings.TrimSpace(c.MIMEType)) {
	case "application/pdf", "application/x-pdf":
		return ArtifactPDF
	case "application/jats+xml", "application/xml", "text/xml":
		return ArtifactXML
	case "text/html", "application/xhtml+xml":
		return ArtifactHTML
	}
	if c.Rights.Access == AccessLandingPage || (c.URL == "" && c.LandingPageURL != "") {
		return ArtifactLanding
	}
	return ArtifactPDF
}

// Work is the normalized aggregate returned to applications and MCP clients.
type Work struct {
	ID                 string                   `json:"id"`
	DOI                string                   `json:"doi,omitempty"`
	Title              string                   `json:"title"`
	Authors            []Author                 `json:"authors,omitempty"`
	Abstract           string                   `json:"abstract,omitempty"`
	Year               int                      `json:"year,omitempty"`
	VenueID            string                   `json:"venue_id,omitempty"`
	VenueISSNs         []string                 `json:"-"` // Resolved against the configured catalog on ingestion.
	VenueName          string                   `json:"-"` // Provider title for records without a usable ISSN.
	CitationCount      int64                    `json:"citation_count,omitempty"`
	ExternalIDs        map[Provider]string      `json:"external_ids,omitempty"`
	ProviderRecords    []ProviderRecord         `json:"provider_records,omitempty"`
	Provenance         map[string][]FieldSource `json:"provenance,omitempty"`
	FullTextCandidates []FullTextCandidate      `json:"fulltext_candidates,omitempty"`
}

// DownloadStatus is the persistent download state machine state.
type DownloadStatus string

const (
	DownloadQueued      DownloadStatus = "queued"
	DownloadResolving   DownloadStatus = "resolving"
	DownloadDownloading DownloadStatus = "downloading"
	DownloadValidating  DownloadStatus = "validating"
	DownloadCompleted   DownloadStatus = "completed"
	DownloadFailed      DownloadStatus = "failed"
)

// DownloadRecord persists resumable transfer state.
type DownloadRecord struct {
	ID            string         `json:"id"`
	WorkID        string         `json:"work_id"`
	CandidateURL  string         `json:"candidate_url"`
	Status        DownloadStatus `json:"status"`
	TemporaryPath string         `json:"temporary_path,omitempty"`
	FinalPath     string         `json:"final_path,omitempty"`
	Offset        int64          `json:"offset"`
	ETag          string         `json:"etag,omitempty"`
	Length        int64          `json:"length,omitempty"`
	SHA256        string         `json:"sha256,omitempty"`
	ErrorCode     string         `json:"error_code,omitempty"`
	UpdatedAt     time.Time      `json:"updated_at"`
}
