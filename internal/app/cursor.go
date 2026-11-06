package app

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"
)

const searchCursorVersion = "v3"

type searchCursorEnvelope struct {
	Version string               `json:"v"`
	Hash    string               `json:"h"`
	Jobs    map[string]jobCursor `json:"j"`
}

type jobCursor struct {
	Next   string `json:"n,omitempty"`
	Last   string `json:"l,omitempty"`
	Failed bool   `json:"f,omitempty"`
}

func requestFingerprint(in normalizedSearch) string {
	payload := struct {
		Query          string            `json:"query"`
		Venues         []string          `json:"venues"`
		Authors        []string          `json:"authors"`
		FromYear       int               `json:"from_year"`
		ToYear         int               `json:"to_year"`
		OpenAccessOnly bool              `json:"open_access_only"`
		Sources        []domain.Provider `json:"sources"`
		Sort           string            `json:"sort"`
		Limit          int               `json:"limit"`
	}{
		Query:          in.Query,
		Venues:         in.Venues,
		Authors:        in.Authors,
		FromYear:       in.FromYear,
		ToYear:         in.ToYear,
		OpenAccessOnly: in.OpenAccessOnly,
		Sources:        in.Sources,
		Sort:           in.Sort,
		Limit:          in.Limit,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte("{}")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func decodeSearchCursor(raw, wantHash string) (map[string]jobCursor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]jobCursor{}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, apperr.New(apperr.CodeInvalidCursor, "malformed cursor")
	}
	var envelope searchCursorEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, apperr.New(apperr.CodeInvalidCursor, "malformed cursor")
	}
	if envelope.Version == "" {
		return nil, apperr.New(apperr.CodeCursorResetRequired, "legacy cursor is no longer accepted")
	}
	if envelope.Version != searchCursorVersion {
		return nil, apperr.New(apperr.CodeCursorResetRequired, "unsupported cursor version")
	}
	if wantHash != "" && envelope.Hash != wantHash {
		return nil, apperr.New(apperr.CodeInvalidCursor, "cursor does not match this query")
	}
	out := make(map[string]jobCursor, len(envelope.Jobs))
	for k, v := range envelope.Jobs {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = v
	}
	return out, nil
}

func encodeSearchCursor(hash string, jobs map[string]jobCursor) string {
	if len(jobs) == 0 {
		return ""
	}
	clean := make(map[string]jobCursor, len(jobs))
	for k, v := range jobs {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if strings.TrimSpace(v.Next) == "" && !v.Failed {
			continue
		}
		clean[k] = v
	}
	if len(clean) == 0 {
		return ""
	}
	raw, err := json.Marshal(searchCursorEnvelope{Version: searchCursorVersion, Hash: hash, Jobs: clean})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func jobInputCursor(cursors map[string]jobCursor, key string) string {
	if cursors == nil {
		return ""
	}
	cur, ok := cursors[key]
	if !ok {
		return ""
	}
	if cur.Failed && strings.TrimSpace(cur.Last) != "" {
		return cur.Last
	}
	return cur.Next
}
