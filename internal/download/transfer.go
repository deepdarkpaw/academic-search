package download

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"github.com/cenkalti/backoff/v5"
)

// transferWithRetry performs the HTTP transfer with bounded retries.
func (m *Manager) transferWithRetry(ctx context.Context, rec *domain.DownloadRecord, candidate domain.FullTextCandidate) error {
	op := func() (struct{}, error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, backoff.Permanent(err)
		}
		if err := m.waitLimiter(ctx, candidate.Provider); err != nil {
			return struct{}{}, backoff.Permanent(err)
		}
		err := m.transferOnce(ctx, rec, candidate)
		if err == nil {
			return struct{}{}, nil
		}
		_ = m.save(ctx, rec)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return struct{}{}, backoff.Permanent(err)
		}
		retryAfter := ""
		var ra *httpRetryError
		if errors.As(err, &ra) {
			retryAfter = ra.retryAfter
			err = ra.err
		}
		return struct{}{}, wrapForRetry(err, retryAfter)
	}

	_, err := backoff.Retry(ctx, op,
		backoff.WithMaxTries(m.maxRetries),
		backoff.WithMaxElapsedTime(0),
		backoff.WithBackOff(backoff.NewExponentialBackOff()),
	)
	if err != nil {
		var permanent *backoff.PermanentError
		if errors.As(err, &permanent) {
			return permanent.Unwrap()
		}
		if errors.Is(err, errInterruptedBody) {
			return apperr.Wrap(apperr.CodeInterrupted, "incomplete PDF transfer", err)
		}
		return err
	}
	return nil
}

// httpRetryError carries Retry-After alongside a transport/status error.
type httpRetryError struct {
	err        error
	retryAfter string
}

func (e *httpRetryError) Error() string { return e.err.Error() }
func (e *httpRetryError) Unwrap() error { return e.err }

func (m *Manager) transferOnce(ctx context.Context, rec *domain.DownloadRecord, candidate domain.FullTextCandidate) error {
	if err := m.prepareTemp(rec); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, candidate.URL, nil)
	if err != nil {
		return apperr.Wrap(apperr.CodeInvalidArgument, "create download request", err)
	}
	if m.userAgent != "" {
		req.Header.Set("User-Agent", m.userAgent)
	}
	req.Header.Set("Accept", pdfAccept)
	// Persisted byte offsets are for the original representation, not gzip.
	req.Header.Set("Accept-Encoding", "identity")

	offset := rec.Offset
	if offset > 0 {
		req.Header.Set("Range", formatRange(offset))
		if isStrongETag(rec.ETag) {
			req.Header.Set("If-Range", rec.ETag)
		}
	}
	if candidate.RequiresCredentials() {
		req = req.WithContext(context.WithValue(req.Context(), authBoundHostKey{}, req.URL.Host))
		if m.authorizer == nil {
			return apperr.New(apperr.CodeAuthRequired, "download authorizer is unavailable")
		}
		if err := m.authorizer.Apply(ctx, candidate, req); err != nil {
			return err
		}
	}

	resp, err := m.client.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if code := apperr.CodeOf(err); code != apperr.CodeInternal {
			return err
		}
		return apperr.Wrap(apperr.CodeProviderUnavailable, "download request failed", err)
	}
	defer resp.Body.Close()

	retryAfter := resp.Header.Get("Retry-After")

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return m.handle416(rec, resp)
	}

	if retriableStatus(resp.StatusCode) {
		code := apperr.CodeProviderUnavailable
		if resp.StatusCode == http.StatusTooManyRequests {
			code = apperr.CodeRateLimited
		}
		return &httpRetryError{
			err:        apperr.New(code, fmt.Sprintf("upstream returned %d", resp.StatusCode)),
			retryAfter: retryAfter,
		}
	}

	const peekSize = 4096
	peek := make([]byte, peekSize)
	n, readErr := io.ReadFull(resp.Body, peek)
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
		if errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded) {
			return readErr
		}
		return &httpRetryError{
			err:        fmt.Errorf("%w: %v", errInterruptedBody, readErr),
			retryAfter: retryAfter,
		}
	}
	peek = peek[:n]

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		if classErr := classifyHTTPError(resp.StatusCode, resp.Header.Get("Content-Type"), peek); classErr != nil {
			return classErr
		}
		return apperr.New(apperr.CodeProviderUnavailable, fmt.Sprintf("upstream returned %d", resp.StatusCode))
	}

	// Classify HTML/login/WAF only for full-object responses. Partial bodies are mid-file.
	if offset == 0 || resp.StatusCode == http.StatusOK {
		if classErr := classifyHTTPError(resp.StatusCode, resp.Header.Get("Content-Type"), peek); classErr != nil {
			return classErr
		}
	}

	if err := m.checkDeclaredLength(resp, offset); err != nil {
		return err
	}

	if (offset == 0 || resp.StatusCode == http.StatusOK) && !hasPDFMagic(peek) {
		return apperr.New(apperr.CodeNotPDF, "response does not start with PDF magic")
	}
	var rangeEnd int64
	if resp.StatusCode == http.StatusPartialContent {
		rangeEnd, err = validatePartial(resp, offset, rec)
		if err != nil {
			if truncateErr := m.truncateTemp(rec); truncateErr != nil {
				return truncateErr
			}
			return err
		}
	} else {
		// A 200 is a new full representation, even when a previous request
		// saved an ETag or length that this response does not provide.
		if offset > 0 {
			if err := m.truncateTemp(rec); err != nil {
				return err
			}
			offset = 0
		}
		rec.Length = max(resp.ContentLength, 0)
		rec.ETag, rec.SHA256 = "", ""
	}

	if etag := strings.TrimSpace(resp.Header.Get("ETag")); isStrongETag(etag) {
		rec.ETag = etag
	}

	flags := os.O_RDWR
	if offset == 0 {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(rec.TemporaryPath, flags, 0o600)
	if err != nil {
		return apperr.Wrap(apperr.CodeStorage, "open temporary file", err)
	}
	// Ensure Windows-safe close path even on error.
	defer func() {
		_ = f.Sync()
		_ = f.Close()
	}()

	// Hash the complete, validated file once in validateAndHash, including
	// the 416-complete case. Partial attempts must not persist a final digest.
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return apperr.Wrap(apperr.CodeStorage, "seek temporary file for append", err)
		}
		if err := f.Truncate(offset); err != nil {
			return apperr.Wrap(apperr.CodeStorage, "truncate temporary file", err)
		}
	} else {
		if err := f.Truncate(0); err != nil {
			return apperr.Wrap(apperr.CodeStorage, "truncate temporary file", err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return apperr.Wrap(apperr.CodeStorage, "seek temporary file", err)
		}
	}

	body := io.MultiReader(bytes.NewReader(peek), resp.Body)
	buf := make([]byte, streamBufferSize)
	var writtenSincePersist int64

	for {
		if err := ctx.Err(); err != nil {
			if sz, sErr := fileSizeStat(f); sErr == nil {
				rec.Offset = sz
			} else {
				rec.Offset = offset
			}
			_ = m.save(ctx, rec)
			return err
		}
		nr, rerr := body.Read(buf)
		if nr > 0 {
			nextTotal := offset + int64(nr)
			if rangeEnd > 0 && nextTotal > rangeEnd {
				resetPartial(rec)
				return apperr.New(apperr.CodeChangedRemote, "response exceeds declared range")
			}
			if nextTotal > m.maxBytes {
				return apperr.New(apperr.CodeInvalidArgument, "download exceeds configured max bytes")
			}
			if _, werr := f.Write(buf[:nr]); werr != nil {
				return apperr.Wrap(apperr.CodeStorage, "write temporary file", werr)
			}
			offset += int64(nr)
			rec.Offset = offset
			writtenSincePersist += int64(nr)
			if writtenSincePersist >= progressPersistBytes {
				if err := f.Sync(); err != nil {
					return apperr.Wrap(apperr.CodeStorage, "sync temporary file", err)
				}
				if err := m.save(ctx, rec); err != nil {
					return err
				}
				writtenSincePersist = 0
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			if errors.Is(rerr, context.Canceled) || errors.Is(rerr, context.DeadlineExceeded) {
				if sz, sErr := fileSizeStat(f); sErr == nil {
					rec.Offset = sz
				}
				_ = m.save(ctx, rec)
				return rerr
			}
			if sz, sErr := fileSizeStat(f); sErr == nil {
				rec.Offset = sz
			}
			_ = m.save(ctx, rec)
			return &httpRetryError{
				err:        fmt.Errorf("%w: %v", errInterruptedBody, rerr),
				retryAfter: retryAfter,
			}
		}
	}

	if err := f.Sync(); err != nil {
		return apperr.Wrap(apperr.CodeStorage, "sync temporary file", err)
	}
	rec.Offset = offset
	if rec.Length > 0 && offset != rec.Length {
		// A partial response can end cleanly (and even contain an older
		// incremental %%EOF) before reaching the declared object length.
		return errInterruptedBody
	}
	rec.Length = offset
	if err := m.save(ctx, rec); err != nil {
		return err
	}
	return nil
}

func fileSizeStat(f *os.File) (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (m *Manager) checkDeclaredLength(resp *http.Response, offset int64) error {
	switch resp.StatusCode {
	case http.StatusOK:
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			v, err := strconv.ParseInt(cl, 10, 64)
			if err == nil && v > m.maxBytes {
				return apperr.New(apperr.CodeInvalidArgument, "declared content length exceeds max bytes")
			}
		}
	case http.StatusPartialContent:
		if _, _, total, star, err := parseContentRange(resp.Header.Get("Content-Range")); err == nil && !star && total > m.maxBytes {
			return apperr.New(apperr.CodeInvalidArgument, "declared content length exceeds max bytes")
		}
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			v, err := strconv.ParseInt(cl, 10, 64)
			if err == nil && offset+v > m.maxBytes {
				return apperr.New(apperr.CodeInvalidArgument, "declared content length exceeds max bytes")
			}
		}
	}
	return nil
}

// validatePartial returns the exclusive expected end offset, even for a
// chunked response that does not carry Content-Length.
func validatePartial(resp *http.Response, offset int64, rec *domain.DownloadRecord) (int64, error) {
	start, end, total, star, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil || star || start != offset || total < 0 || end >= total {
		return 0, apperr.New(apperr.CodeChangedRemote, "invalid Content-Range on partial response")
	}
	if rec.Length > 0 && rec.Length != total {
		return 0, apperr.New(apperr.CodeChangedRemote, "inconsistent object length")
	}
	if resp.ContentLength >= 0 && resp.ContentLength != end-start+1 {
		return 0, apperr.New(apperr.CodeChangedRemote, "Content-Length inconsistent with Content-Range")
	}
	if offset > 0 {
		// Servers may omit ETag on an If-Range match, but a supplied validator
		// must still be strong and match the version we are resuming.
		etag := strings.TrimSpace(resp.Header.Get("ETag"))
		if !isStrongETag(rec.ETag) || (etag != "" && etag != rec.ETag) {
			return 0, apperr.New(apperr.CodeChangedRemote, "remote ETag changed; restart required")
		}
	}
	rec.Length = total
	return end + 1, nil
}

func (m *Manager) handle416(rec *domain.DownloadRecord, resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_, _, total, star, err := parseContentRange(resp.Header.Get("Content-Range"))
	etag := strings.TrimSpace(resp.Header.Get("ETag"))
	if err == nil && star && total == rec.Offset && rec.Offset > 0 && total <= m.maxBytes &&
		(rec.Length == 0 || rec.Length == total) && isStrongETag(rec.ETag) && (etag == "" || etag == rec.ETag) {
		rec.Length = total
		return nil
	}
	if err := m.truncateTemp(rec); err != nil {
		return err
	}
	return apperr.New(apperr.CodeChangedRemote, "range not satisfiable; restart required")
}

func (m *Manager) truncateTemp(rec *domain.DownloadRecord) error {
	if rec.TemporaryPath == "" {
		return nil
	}
	if err := os.Remove(rec.TemporaryPath); err != nil && !os.IsNotExist(err) {
		return apperr.Wrap(apperr.CodeStorage, "remove temporary file", err)
	}
	resetPartial(rec)
	return nil
}

func resetPartial(rec *domain.DownloadRecord) {
	rec.Offset, rec.Length = 0, 0
	rec.ETag, rec.SHA256 = "", ""
}

func hashFile(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, apperr.Wrap(apperr.CodeStorage, "open file for hashing", err)
	}
	defer file.Close()
	hash := sha256.New()
	written, err := io.CopyBuffer(hash, file, make([]byte, streamBufferSize))
	if err != nil {
		return "", written, apperr.Wrap(apperr.CodeStorage, "hash file", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), written, nil
}
