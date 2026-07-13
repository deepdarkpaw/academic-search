// Package download implements a recoverable PDF download state machine.
package download

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
	"academic-search/internal/domain"

	"github.com/panjf2000/ants/v2"
	"golang.org/x/time/rate"
)

const (
	defaultMaxRetries    uint = 4
	defaultReleaseWait        = 30 * time.Second
	streamBufferSize          = 128 * 1024
	progressPersistBytes      = 1 << 20 // ~1MB
)

// Repository persists download records.
type Repository interface {
	SaveDownload(context.Context, domain.DownloadRecord) error
	GetDownload(context.Context, string) (domain.DownloadRecord, bool, error)
	ListIncompleteDownloads(context.Context) ([]domain.DownloadRecord, error)
}

// Validator validates a completed PDF file.
type Validator interface {
	Validate(path string) error
}

// Config configures the download manager.
type Config struct {
	Root        string
	MaxBytes    int64
	Concurrency int
	MaxRetries  uint
	UserAgent   string
	Limiters    map[domain.Provider]*rate.Limiter
	Authorizer  interface {
		Apply(context.Context, domain.FullTextCandidate, *http.Request) error
	}
	AllowPrivateNetworks bool
}

// Result is an asynchronous download outcome.
type Result struct {
	Record domain.DownloadRecord
	Err    error
}

// Manager coordinates recoverable PDF downloads.
type Manager struct {
	root       string
	maxBytes   int64
	maxRetries uint
	userAgent  string
	limiters   map[domain.Provider]*rate.Limiter
	client     *http.Client
	repo       Repository
	validator  Validator
	pool       *ants.Pool
	authorizer interface {
		Apply(context.Context, domain.FullTextCandidate, *http.Request) error
	}
	allowPrivateNetworks bool
	locksMu              sync.Mutex
	recordLocks          map[string]*recordLock
	mu                   sync.Mutex
	closed               bool
	inflight             sync.WaitGroup
}

type recordLock struct {
	mu   sync.Mutex
	refs int
}

type authBoundHostKey struct{}

var forbiddenNetworkPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// New constructs a Manager. client may be nil (defaults to http.DefaultClient).
// validator may be nil (defaults to NewStrictPDFValidator).
func New(cfg Config, client *http.Client, repo Repository, validator Validator) (*Manager, error) {
	if repo == nil {
		return nil, apperr.New(apperr.CodeInvalidArgument, "download repository is required")
	}
	if cfg.Root == "" {
		return nil, apperr.New(apperr.CodeInvalidArgument, "download root is required")
	}
	if cfg.MaxBytes <= 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "download max bytes must be positive")
	}
	if cfg.Concurrency < 1 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "download concurrency must be at least 1")
	}
	root, err := filepath.Abs(filepath.Clean(cfg.Root))
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidArgument, "resolve download root", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, apperr.Wrap(apperr.CodeStorage, "create download root", err)
	}
	client = secureHTTPClient(client, cfg.AllowPrivateNetworks)
	if validator == nil {
		validator = NewStrictPDFValidator()
	}
	maxRetries := cfg.MaxRetries
	if maxRetries == 0 {
		maxRetries = defaultMaxRetries
	}
	pool, err := ants.NewPool(cfg.Concurrency, ants.WithPanicHandler(func(any) {
		// Panic is absorbed so one bad task cannot kill the process.
	}))
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, "create download worker pool", err)
	}
	limiters := cfg.Limiters
	if limiters == nil {
		limiters = map[domain.Provider]*rate.Limiter{}
	}
	return &Manager{
		root:                 root,
		maxBytes:             cfg.MaxBytes,
		maxRetries:           maxRetries,
		userAgent:            cfg.UserAgent,
		limiters:             limiters,
		client:               client,
		repo:                 repo,
		validator:            validator,
		pool:                 pool,
		authorizer:           cfg.Authorizer,
		allowPrivateNetworks: cfg.AllowPrivateNetworks,
		recordLocks:          make(map[string]*recordLock),
	}, nil
}

// Download runs a single download synchronously.
func (m *Manager) Download(ctx context.Context, workID string, candidate domain.FullTextCandidate, filename string, creds access.Credentials) (domain.DownloadRecord, error) {
	if err := m.ensureOpen(); err != nil {
		return domain.DownloadRecord{}, err
	}
	if workID == "" {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "work id is required")
	}
	decision := access.Evaluate(candidate, creds)
	if !decision.Allowed {
		return domain.DownloadRecord{}, apperr.New(decision.Code, decision.Reason)
	}
	candidateURL, err := url.Parse(candidate.URL)
	if err != nil {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "candidate URL is invalid")
	}
	if err := validateNetworkURL(ctx, candidateURL, m.allowPrivateNetworks); err != nil {
		return domain.DownloadRecord{}, err
	}
	finalPath, tempPath, _, err := resolvePaths(m.root, filename)
	if err != nil {
		return domain.DownloadRecord{}, err
	}
	id := recordID(workID, candidate.URL, finalPath)
	unlock := m.lockRecord(id)
	defer unlock()
	return m.runLocked(ctx, id, workID, candidate, finalPath, tempPath)
}

func secureHTTPClient(client *http.Client, allowPrivate bool) *http.Client {
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if !allowPrivate {
			transport.DialContext = publicDialContext
		}
		client = &http.Client{Transport: transport}
	} else {
		clone := *client
		client = &clone
	}
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if err := validateNetworkURL(request.Context(), request.URL, allowPrivate); err != nil {
			return err
		}
		if len(via) > 0 {
			if bound, _ := via[0].Context().Value(authBoundHostKey{}).(string); bound != "" && !strings.EqualFold(bound, request.URL.Host) {
				return apperr.New(apperr.CodePolicyDenied, "credentialed download redirect changed host")
			}
		}
		if previousRedirect != nil {
			return previousRedirect(request, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return client
}

func validateNetworkURL(ctx context.Context, target *url.URL, allowPrivate bool) error {
	if target == nil || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return apperr.New(apperr.CodeInvalidArgument, "candidate URL must be an HTTP(S) URL without userinfo")
	}
	if allowPrivate {
		return nil
	}
	host := target.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicIP(ip) {
			return apperr.New(apperr.CodePolicyDenied, "candidate URL resolves to a private or local address")
		}
		return nil
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return apperr.Wrap(apperr.CodeProviderUnavailable, "resolve candidate host", err)
	}
	if len(addresses) == 0 {
		return apperr.New(apperr.CodeProviderUnavailable, "candidate host has no addresses")
	}
	for _, address := range addresses {
		if !isPublicIP(address.IP) {
			return apperr.New(apperr.CodePolicyDenied, "candidate URL resolves to a private or local address")
		}
	}
	return nil
}

func isPublicIP(ip net.IP) bool {
	address, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	address = address.Unmap()
	if !address.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range forbiddenNetworkPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

func publicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{}
	var lastErr error
	for _, resolved := range addresses {
		if !isPublicIP(resolved.IP) {
			return nil, apperr.New(apperr.CodePolicyDenied, "dial target is private or local")
		}
		connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(resolved.IP.String(), port))
		if dialErr == nil {
			return connection, nil
		}
		lastErr = dialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, apperr.New(apperr.CodeProviderUnavailable, "dial target has no public addresses")
}

// Submit schedules a download on the bounded worker pool.
// The returned channel has buffer 1 so the worker never blocks on an unread result.
func (m *Manager) Submit(ctx context.Context, workID string, candidate domain.FullTextCandidate, filename string, creds access.Credentials) (<-chan Result, error) {
	if err := m.ensureOpen(); err != nil {
		return nil, err
	}
	out := make(chan Result, 1)
	// Capture values; do not rely on caller mutation safety beyond this point.
	m.inflight.Add(1)
	err := m.pool.Submit(func() {
		defer m.inflight.Done()
		defer close(out)
		defer func() {
			if recover() != nil {
				out <- Result{Err: apperr.New(apperr.CodeInternal, "download task panicked")}
			}
		}()
		rec, err := m.Download(ctx, workID, candidate, filename, creds)
		out <- Result{Record: rec, Err: err}
	})
	if err != nil {
		m.inflight.Done()
		close(out)
		return nil, apperr.Wrap(apperr.CodeInternal, "submit download task", err)
	}
	return out, nil
}

// Recover reconciles incomplete records with on-disk temporary files.
// It does not start network transfers. Active intermediate statuses are marked failed/interrupted.
func (m *Manager) Recover(ctx context.Context) ([]domain.DownloadRecord, error) {
	if err := m.ensureOpen(); err != nil {
		return nil, err
	}
	items, err := m.repo.ListIncompleteDownloads(ctx)
	if err != nil {
		return nil, err
	}
	// Stable order is already UpdatedAt ASC, ID ASC from storage; re-sort defensively.
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].UpdatedAt.Before(items[j].UpdatedAt)
	})

	out := make([]domain.DownloadRecord, 0, len(items))
	for _, rec := range items {
		unlock := m.lockRecord(rec.ID)
		// Re-load latest under lock.
		latest, found, err := m.repo.GetDownload(ctx, rec.ID)
		if err != nil {
			unlock()
			return out, err
		}
		if !found {
			unlock()
			continue
		}
		rec = latest
		if rec.TemporaryPath != "" {
			if size, err := fileSize(rec.TemporaryPath); err == nil {
				rec.Offset = size
			}
		}
		switch rec.Status {
		case domain.DownloadResolving, domain.DownloadDownloading, domain.DownloadValidating:
			rec.Status = domain.DownloadFailed
			rec.ErrorCode = "interrupted"
			rec.UpdatedAt = time.Now().UTC()
			if err := m.repo.SaveDownload(ctx, rec); err != nil {
				unlock()
				return out, err
			}
		}
		out = append(out, rec)
		unlock()
	}
	return out, nil
}

// Close releases the worker pool after waiting for in-flight tasks.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	m.mu.Unlock()

	// Wait for submitted tasks to finish within a bounded window.
	done := make(chan struct{})
	go func() {
		m.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(defaultReleaseWait):
	}
	if err := m.pool.ReleaseTimeout(defaultReleaseWait); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "release download worker pool", err)
	}
	return nil
}

func (m *Manager) ensureOpen() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return apperr.New(apperr.CodeInternal, "download manager is closed")
	}
	return nil
}

func (m *Manager) lockRecord(id string) func() {
	m.locksMu.Lock()
	entry := m.recordLocks[id]
	if entry == nil {
		entry = &recordLock{}
		m.recordLocks[id] = entry
	}
	entry.refs++
	m.locksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		m.locksMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(m.recordLocks, id)
		}
		m.locksMu.Unlock()
	}
}

func (m *Manager) waitLimiter(ctx context.Context, provider domain.Provider) error {
	if m.limiters == nil {
		return nil
	}
	lim := m.limiters[provider]
	if lim == nil {
		return nil
	}
	if err := lim.Wait(ctx); err != nil {
		return apperr.Wrap(apperr.CodeInternal, "wait rate limiter", err)
	}
	return nil
}

func (m *Manager) save(ctx context.Context, rec *domain.DownloadRecord) error {
	rec.UpdatedAt = time.Now().UTC()
	saveCtx := ctx
	var cancel context.CancelFunc
	if ctx.Err() != nil {
		saveCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	if err := m.repo.SaveDownload(saveCtx, *rec); err != nil {
		return err
	}
	return nil
}

func (m *Manager) fail(ctx context.Context, rec *domain.DownloadRecord, err error) (domain.DownloadRecord, error) {
	if rec == nil {
		return domain.DownloadRecord{}, err
	}
	rec.Status = domain.DownloadFailed
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		rec.ErrorCode = "interrupted"
	} else {
		rec.ErrorCode = string(apperr.CodeOf(err))
	}
	_ = m.save(ctx, rec)
	return *rec, err
}

// runLocked executes the download state machine for a locked record id.
func (m *Manager) runLocked(ctx context.Context, id, workID string, candidate domain.FullTextCandidate, finalPath, tempPath string) (domain.DownloadRecord, error) {
	existing, found, err := m.repo.GetDownload(ctx, id)
	if err != nil {
		return domain.DownloadRecord{}, err
	}

	// Skip when completed record + existing final file still passes validator.
	if found && existing.Status == domain.DownloadCompleted && existing.FinalPath != "" && fileExists(existing.FinalPath) {
		if vErr := m.validator.Validate(existing.FinalPath); vErr == nil {
			return existing, nil
		}
	}

	rec := domain.DownloadRecord{
		ID:            id,
		WorkID:        workID,
		CandidateURL:  candidate.URL,
		Status:        domain.DownloadQueued,
		TemporaryPath: tempPath,
		FinalPath:     finalPath,
		Offset:        0,
	}
	if found {
		// Preserve resume metadata when re-attempting a failed download of the same id.
		rec.Offset = existing.Offset
		rec.ETag = existing.ETag
		rec.Length = existing.Length
		rec.SHA256 = existing.SHA256
		rec.TemporaryPath = existing.TemporaryPath
		if rec.TemporaryPath == "" {
			rec.TemporaryPath = tempPath
		}
		rec.FinalPath = finalPath
	}
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
	}

	rec.Status = domain.DownloadResolving
	rec.ErrorCode = ""
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
	}

	// Prepare temp for resume or restart.
	if err := m.prepareTemp(&rec); err != nil {
		return m.fail(ctx, &rec, err)
	}

	rec.Status = domain.DownloadDownloading
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
	}

	if err := m.transferWithRetry(ctx, &rec, candidate); err != nil {
		// Keep .tmp; persist current offset and stable error code.
		return m.fail(ctx, &rec, err)
	}

	rec.Status = domain.DownloadValidating
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
	}

	sha, err := m.validateAndHash(ctx, &rec)
	if err != nil {
		return m.fail(ctx, &rec, err)
	}
	rec.SHA256 = sha

	final, err := m.finalize(ctx, &rec, sha)
	if err != nil {
		return m.fail(ctx, &rec, err)
	}
	return final, nil
}

// prepareTemp decides whether to resume or truncate the temporary file.
func (m *Manager) prepareTemp(rec *domain.DownloadRecord) error {
	temp := rec.TemporaryPath
	if temp == "" {
		return apperr.New(apperr.CodeInternal, "temporary path is empty")
	}
	size, err := fileSize(temp)
	if err != nil {
		if os.IsNotExist(err) {
			rec.Offset = 0
			return nil
		}
		return apperr.Wrap(apperr.CodeStorage, "stat temporary file", err)
	}
	// Resume only if tmp exists, persisted offset equals file size, and ETag is strong.
	if size > 0 && rec.Offset == size && isStrongETag(rec.ETag) {
		return nil
	}
	// Truncate / restart.
	if err := os.Remove(temp); err != nil && !os.IsNotExist(err) {
		return apperr.Wrap(apperr.CodeStorage, "remove temporary file", err)
	}
	rec.Offset = 0
	// Keep ETag for If-Range only when strong; otherwise clear.
	if !isStrongETag(rec.ETag) {
		rec.ETag = ""
	} else if size != rec.Offset {
		// Offset mismatch: clear etag to force full object when server ignores range carefully.
		// Spec: otherwise truncate/restart. Keep strong ETag so If-Range can still short-circuit.
	}
	return nil
}

func (m *Manager) validateAndHash(ctx context.Context, rec *domain.DownloadRecord) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	temp := rec.TemporaryPath
	if ok, err := hasEOFMarkerFile(temp); err != nil {
		return "", err
	} else if !ok {
		return "", apperr.New(apperr.CodeCorrupted, "pdf missing %%EOF marker")
	}
	if err := m.validator.Validate(temp); err != nil {
		return "", err
	}
	sum, _, err := hashFile(temp)
	return sum, err
}

func (m *Manager) finalize(ctx context.Context, rec *domain.DownloadRecord, sha string) (domain.DownloadRecord, error) {
	temp := rec.TemporaryPath
	target := rec.FinalPath

	// Windows-safe: ensure no open handles (caller closed streams already).
	if !fileExists(target) {
		if err := os.Rename(temp, target); err != nil {
			return *rec, apperr.Wrap(apperr.CodeStorage, "rename temporary file to final path", err)
		}
	} else {
		existingSHA, _, err := hashFile(target)
		if err != nil {
			return *rec, err
		}
		if existingSHA == sha {
			// Same content: skip rename and delete temp.
			_ = os.Remove(temp)
		} else {
			// Different content: choose deterministic name-<first8sha>.pdf without overwrite.
			alt := conflictPath(target, sha)
			if fileExists(alt) {
				altSHA, _, err := hashFile(alt)
				if err == nil && altSHA == sha {
					_ = os.Remove(temp)
					target = alt
				} else if err == nil {
					// Extremely unlikely collision on first 8; still do not overwrite.
					return *rec, apperr.New(apperr.CodeStorage, "conflict path already exists with different content")
				} else {
					return *rec, apperr.Wrap(apperr.CodeStorage, "stat conflict path", err)
				}
			} else {
				if err := os.Rename(temp, alt); err != nil {
					return *rec, apperr.Wrap(apperr.CodeStorage, "rename temporary file to conflict path", err)
				}
				target = alt
			}
		}
	}

	size, _ := fileSize(target)
	rec.Status = domain.DownloadCompleted
	rec.FinalPath = target
	rec.TemporaryPath = ""
	rec.Offset = size
	rec.Length = size
	rec.SHA256 = sha
	rec.ErrorCode = ""
	if err := m.save(ctx, rec); err != nil {
		return *rec, err
	}
	// Best-effort cleanup if temp somehow remains.
	_ = os.Remove(temp)
	return *rec, nil
}

// unused import guard helper used by transfer.
func formatRange(offset int64) string {
	return fmt.Sprintf("bytes=%d-", offset)
}
