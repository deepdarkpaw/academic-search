package provider

import "academic-search/internal/domain"

// CursorKind describes how a provider pages results.
type CursorKind string

const (
	CursorOpaque CursorKind = "opaque"
	CursorOffset CursorKind = "offset"
	CursorPage   CursorKind = "page"
)

// DatePrecision is the finest date filter a provider can apply server-side.
type DatePrecision string

const (
	DateNone  DatePrecision = "none"
	DateYear  DatePrecision = "year"
	DateMonth DatePrecision = "month"
	DateDay   DatePrecision = "day"
)

// FilterSupport records which provider-neutral filters can be pushed upstream.
type FilterSupport struct {
	Query      bool
	Author     bool
	Year       bool
	DateRange  bool
	ISSN       bool
	OpenAccess bool
}

// Capability is the static contract for one provider. Runtime health is separate.
type Capability struct {
	Name            domain.Provider
	Search          bool
	Detail          bool
	FullText        bool
	Citations       bool
	PageSizes       []int
	DefaultPageSize int
	MaxPageSize     int
	Cursor          CursorKind
	MaxWindow       int64
	TotalReliable   bool
	DatePrecision   DatePrecision
	Filters         FilterSupport
	Exhaustive      bool
}

// ClampPageSize returns a legal page size for the capability.
func (c Capability) ClampPageSize(want int) int {
	def := c.DefaultPageSize
	if def <= 0 {
		def = 25
	}
	if want <= 0 {
		want = def
	}
	if c.MaxPageSize > 0 && want > c.MaxPageSize {
		want = c.MaxPageSize
	}
	if len(c.PageSizes) == 0 {
		return want
	}
	best := c.PageSizes[0]
	for _, size := range c.PageSizes {
		if size == want {
			return size
		}
		if size <= want && size > best {
			best = size
		}
	}
	if want < c.PageSizes[0] {
		return c.PageSizes[0]
	}
	return best
}

// KnownCapability returns the static capability for a built-in provider.
func KnownCapability(name domain.Provider) Capability {
	switch name {
	case domain.ProviderDOAJ:
		return Capability{
			Name: name, Search: true, Detail: true,
			DefaultPageSize: 25, MaxPageSize: 50, Cursor: CursorPage, MaxWindow: 1000,
			TotalReliable: true, DatePrecision: DateYear,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true, OpenAccess: true},
		}
	case domain.ProviderJStage:
		return Capability{
			Name: name, Search: true,
			DefaultPageSize: 25, MaxPageSize: 100, Cursor: CursorOffset,
			TotalReliable: true, DatePrecision: DateYear,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true},
		}
	case domain.ProviderCrossref:
		return Capability{
			Name: name, Search: true, Detail: true,
			DefaultPageSize: 25, MaxPageSize: 1000, Cursor: CursorOpaque,
			TotalReliable: false, DatePrecision: DateDay, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, DateRange: true, ISSN: true, OpenAccess: true},
		}
	case domain.ProviderOpenAlex:
		return Capability{
			Name: name, Search: true, Detail: true, Citations: true,
			DefaultPageSize: 25, MaxPageSize: 100, Cursor: CursorOpaque,
			TotalReliable: true, DatePrecision: DateDay, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, DateRange: true, ISSN: true, OpenAccess: true},
		}
	case domain.ProviderArXiv:
		return Capability{
			Name: name, Search: true, Detail: true, FullText: true,
			DefaultPageSize: 25, MaxPageSize: 100, Cursor: CursorOffset,
			TotalReliable: true, DatePrecision: DateNone, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true},
		}
	case domain.ProviderIEEE:
		return Capability{
			Name: name, Search: true, Detail: true,
			DefaultPageSize: 25, MaxPageSize: 200, Cursor: CursorOffset,
			TotalReliable: true, DatePrecision: DateYear, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true, OpenAccess: true},
		}
	case domain.ProviderCambridge, domain.ProviderHPLPB, domain.ProviderSciEngine, domain.ProviderOptica:
		return Capability{
			Name: name, Search: true, Detail: name != domain.ProviderOptica,
			DefaultPageSize: 25, MaxPageSize: 100, Cursor: CursorPage,
			TotalReliable: name != domain.ProviderCambridge, DatePrecision: DateYear, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true},
		}
	case domain.ProviderWOS:
		return Capability{
			Name: name, Search: true, Detail: true, Citations: true,
			PageSizes: []int{10, 25, 50}, DefaultPageSize: 50, MaxPageSize: 50,
			Cursor: CursorPage, TotalReliable: true, DatePrecision: DateYear, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true},
		}
	case domain.ProviderSpringer:
		return Capability{
			Name: name, Search: true, Detail: true, FullText: true,
			PageSizes: []int{10, 20, 25, 100}, DefaultPageSize: 25, MaxPageSize: 25,
			Cursor: CursorOffset, TotalReliable: true, DatePrecision: DateDay, Exhaustive: true,
			Filters: FilterSupport{Query: true, Author: true, Year: true, DateRange: true, ISSN: true, OpenAccess: true},
		}
	case domain.ProviderScienceDirect:
		return Capability{
			Name: name, Search: true, Detail: true, FullText: true, Citations: true,
			PageSizes: []int{10, 25, 50, 100}, DefaultPageSize: 100, MaxPageSize: 100,
			Cursor: CursorOffset, MaxWindow: 6000, TotalReliable: true,
			DatePrecision: DateYear, Exhaustive: false,
			Filters: FilterSupport{Query: true, Author: true, Year: true, ISSN: true, OpenAccess: true},
		}
	default:
		return Capability{
			Name: name, Search: true,
			DefaultPageSize: 25, MaxPageSize: 100, Cursor: CursorOpaque,
			DatePrecision: DateNone, Filters: FilterSupport{Query: true},
		}
	}
}

// WithSpringerPlan adjusts Springer page size for a confirmed account plan.
func WithSpringerPlan(c Capability, plan string) Capability {
	switch plan {
	case "premium":
		c.MaxPageSize = 100
		c.DefaultPageSize = 100
	default:
		c.MaxPageSize = 25
		c.DefaultPageSize = 25
	}
	return c
}
