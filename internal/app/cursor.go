package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

const (
	searchCursorVersion = "v5"
	// Crossref's server-side cursors expire after five minutes of inactivity.
	searchCursorTTL = 4 * time.Minute
	maxCursorBytes  = 32 << 20
	maxCursorCount  = 256
)

// Remaining hits contain server-issued URLs. Never serialize them into a
// client-controlled cursor, or a modified cursor could mint download grants.
type searchState struct {
	Jobs    map[string]jobCursor
	Pending []searchHit
	Seen    []string
}

type searchHit struct {
	Work     domain.Work
	Provider domain.Provider
	Job      string
	Rank     int
}

type jobCursor struct {
	Next   string
	Offset int
	Done   bool
	Failed bool
}

type cursorEntry struct {
	query   string
	data    []byte
	expires time.Time
}

// searchCursors holds immutable snapshots. Replaying or concurrently reading a
// cursor cannot consume another reader's buffered results.
type searchCursors struct {
	mu      sync.Mutex
	entries map[string]cursorEntry
	bytes   int
}

func requestFingerprint(in normalizedSearch) string {
	in.Cursor = ""
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (c *searchCursors) save(query string, data []byte) (string, error) {
	if len(data) > maxCursorBytes {
		return "", apperr.New(apperr.CodeCapped, "search snapshot too large; narrow the search or use research_start")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]cursorEntry)
	}
	for len(c.entries) >= maxCursorCount || c.bytes+len(data) > maxCursorBytes {
		oldest := ""
		for token, entry := range c.entries {
			if oldest == "" || entry.expires.Before(c.entries[oldest].expires) {
				oldest = token
			}
		}
		c.bytes -= len(c.entries[oldest].data)
		delete(c.entries, oldest)
	}
	token := searchCursorVersion + "." + rand.Text()
	c.entries[token] = cursorEntry{query: query, data: data, expires: time.Now().Add(searchCursorTTL)}
	c.bytes += len(data)
	return token, nil
}

func (c *searchCursors) load(in normalizedSearch) (searchState, error) {
	if in.Cursor == "" {
		return searchState{Jobs: make(map[string]jobCursor)}, nil
	}
	if !strings.HasPrefix(in.Cursor, searchCursorVersion+".") {
		return searchState{}, apperr.New(apperr.CodeCursorResetRequired, "unsupported cursor; restart search")
	}
	c.mu.Lock()
	entry, ok := c.entries[in.Cursor]
	c.mu.Unlock()
	if !ok || !entry.expires.After(time.Now()) {
		return searchState{}, apperr.New(apperr.CodeCursorResetRequired, "expired cursor; restart search")
	}
	if entry.query != requestFingerprint(in) {
		return searchState{}, apperr.New(apperr.CodeInvalidCursor, "cursor does not match this query")
	}
	var state searchState
	if err := json.Unmarshal(entry.data, &state); err != nil {
		return searchState{}, apperr.Wrap(apperr.CodeInternal, "decode search state", err)
	}
	return state, nil
}
