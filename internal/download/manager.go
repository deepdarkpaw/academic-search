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
	defaultMaxRetries      uint = 4
	defaultReleaseWait          = 30 * time.Second
	defaultTransferTimeout      = 20 * time.Minute
	streamBufferSize            = 128 * 1024
	progressPersistBytes        = 1 << 20 // ~1MB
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
	DoHURL      string
	Timeout     time.Duration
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
	timeout    time.Duration
	userAgent  string
	limiters   map[domain.Provider]*rate.Limiter
	client     *http.Client
	repo       Repository
	validator  Validator
	pool       *ants.Pool
	authorizer interface {
		Apply(context.Context, domain.FullTextCandidate, *http.Request) error
	}
	network     networkPolicy
	locksMu     sync.Mutex
	recordLocks map[string]*recordLock
	mu          sync.Mutex
	closed      bool
	inflight    sync.WaitGroup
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
// validator may be nil (defaults to NewPDFValidator).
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
	if cfg.Timeout < 0 {
		return nil, apperr.New(apperr.CodeInvalidArgument, "download timeout cannot be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = defaultTransferTimeout
	}
	root, err := filepath.Abs(filepath.Clean(cfg.Root))
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInvalidArgument, "resolve download root", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, apperr.Wrap(apperr.CodeStorage, "create download root", err)
	}
	policy, err := newNetworkPolicy(cfg)
	if err != nil {
		return nil, err
	}
	client = secureHTTPClient(client, policy)
	if validator == nil {
		validator = NewPDFValidator()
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
		root:        root,
		maxBytes:    cfg.MaxBytes,
		maxRetries:  maxRetries,
		timeout:     cfg.Timeout,
		userAgent:   cfg.UserAgent,
		limiters:    limiters,
		client:      client,
		repo:        repo,
		validator:   validator,
		pool:        pool,
		authorizer:  cfg.Authorizer,
		network:     policy,
		recordLocks: make(map[string]*recordLock),
	}, nil
}

// Download uses the same bounded workers as Submit, including for MCP calls.
func (m *Manager) Download(ctx context.Context, workID string, candidate domain.FullTextCandidate, filename string, creds access.Credentials) (domain.DownloadRecord, error) {
	ch, err := m.Submit(ctx, workID, candidate, filename, creds)
	if err != nil {
		return domain.DownloadRecord{}, err
	}
	result := <-ch
	return result.Record, result.Err
}

func (m *Manager) download(ctx context.Context, workID string, candidate domain.FullTextCandidate, filename string, creds access.Credentials) (domain.DownloadRecord, error) {
	if err := ctx.Err(); err != nil {
		return domain.DownloadRecord{}, err
	}
	if workID == "" {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "work id is required")
	}
	decision := access.Evaluate(candidate, creds)
	if !decision.Allowed {
		return domain.DownloadRecord{}, apperr.New(decision.Code, decision.Reason)
	}
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	finalPath, tempPath, _, err := resolvePaths(m.root, filename)
	if err != nil {
		return domain.DownloadRecord{}, err
	}
	id := recordID(workID, candidate.URL, finalPath)
	// Different records can still publish to the same file (including
	// case variants on Windows). Serialize the destination, not just the ID.
	unlock := m.lockRecord(strings.ToLower(finalPath))
	defer unlock()
	return m.runLocked(ctx, id, workID, candidate, finalPath, tempPath)
}

func secureHTTPClient(client *http.Client, policy networkPolicy) *http.Client {
	if client == nil {
		client = &http.Client{}
	} else {
		clone := *client
		client = &clone
	}
	if !policy.allowPrivate {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = policy.dialContext
		transport.ResponseHeaderTimeout = 30 * time.Second
		if policy.doh != nil {
			// The dialer must connect to the validated IP, not delegate name
			// resolution to an HTTP CONNECT proxy.
			transport.Proxy = nil
		}
		client.Transport = transport
	}
	previousRedirect := client.CheckRedirect
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if err := policy.validateURL(request.Context(), request.URL); err != nil {
			return err
		}
		if len(via) > 0 {
			if bound, _ := via[0].Context().Value(authBoundHostKey{}).(string); bound != "" && (!strings.EqualFold(bound, request.URL.Host) || (via[0].URL.Scheme == "https" && request.URL.Scheme != "https")) {
				return apperr.New(apperr.CodePolicyDenied, "credentialed download redirect changed host or left HTTPS")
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

func (p networkPolicy) validateURL(ctx context.Context, target *url.URL) error {
	if target == nil || target.User != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return apperr.New(apperr.CodeInvalidArgument, "candidate URL must be an HTTP(S) URL without userinfo")
	}
	if p.allowPrivate {
		return nil
	}
	_, err := p.resolve(ctx, target.Hostname(), false)
	return err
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

func (p networkPolicy) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addresses, err := p.resolve(ctx, host, true)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, resolved := range addresses {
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
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, apperr.New(apperr.CodeInternal, "download manager is closed")
	}
	// Register before Close can start waiting, even when the pool is busy.
	m.inflight.Add(1)
	m.mu.Unlock()
	out := make(chan Result, 1)
	err := m.pool.Submit(func() {
		defer m.inflight.Done()
		defer close(out)
		defer func() {
			if recover() != nil {
				out <- Result{Err: apperr.New(apperr.CodeInternal, "download task panicked")}
			}
		}()
		rec, err := m.download(ctx, workID, candidate, filename, creds)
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
		unlock := m.lockRecord(strings.ToLower(rec.FinalPath))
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
		if rec.Status == domain.DownloadCompleted {
			unlock()
			continue
		}
		if rec.TemporaryPath != "" && filepath.Dir(rec.TemporaryPath) == m.root {
			info, err := os.Lstat(rec.TemporaryPath)
			switch {
			case os.IsNotExist(err):
				rec.Offset = 0
			case err != nil || !info.Mode().IsRegular():
				unlock()
				return out, apperr.New(apperr.CodeStorage, "cannot inspect partial download")
			default:
				rec.Offset = info.Size()
			}
		}
		switch rec.Status {
		case domain.DownloadQueued, domain.DownloadResolving, domain.DownloadDownloading, domain.DownloadValidating:
			rec.Status = domain.DownloadFailed
			rec.ErrorCode = string(apperr.CodeInterrupted)
		}
		if rec.Status != latest.Status || rec.Offset != latest.Offset {
			if err := m.save(ctx, &rec); err != nil {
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

	if err := checkRegularFile(finalPath); err != nil {
		return domain.DownloadRecord{}, err
	}
	// A valid but different paper may have replaced the original file.
	// Confirm identity before reuse, without requiring DNS for a local hit.
	if found && existing.Status == domain.DownloadCompleted && existing.SHA256 != "" &&
		(existing.FinalPath == finalPath || existing.FinalPath == conflictPath(finalPath, existing.SHA256)) && fileExists(existing.FinalPath) {
		if err := checkRegularFile(existing.FinalPath); err != nil {
			return domain.DownloadRecord{}, err
		}
		digest, size, err := hashFile(existing.FinalPath)
		if err != nil {
			return domain.DownloadRecord{}, err
		}
		if size == existing.Length && digest == existing.SHA256 && m.validator.Validate(existing.FinalPath) == nil {
			return existing, nil
		}
	}
	candidateURL, err := url.Parse(candidate.URL)
	if err != nil {
		return domain.DownloadRecord{}, apperr.New(apperr.CodeInvalidArgument, "candidate URL is invalid")
	}
	if err := m.network.validateURL(ctx, candidateURL); err != nil {
		return domain.DownloadRecord{}, err
	}

	// Only resume the previous plain .tmp path if this record owns it.
	// New partials are isolated even across different copies of one paper.
	if !found || existing.TemporaryPath != tempPath {
		tempPath = partialPath(m.root, id)
	}
	if err := checkRegularFile(tempPath); err != nil {
		return domain.DownloadRecord{}, err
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
	if found && existing.TemporaryPath == tempPath && existing.Status != domain.DownloadCompleted && existing.ErrorCode != string(apperr.CodeCorrupted) {
		rec.Offset, rec.Length, rec.ETag = existing.Offset, existing.Length, existing.ETag
	}
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
	}

	rec.Status = domain.DownloadResolving
	rec.ErrorCode = ""
	if err := m.save(ctx, &rec); err != nil {
		return rec, err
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
	info, err := os.Lstat(temp)
	if os.IsNotExist(err) {
		resetPartial(rec)
		return nil
	}
	if err != nil {
		return apperr.Wrap(apperr.CodeStorage, "stat temporary file", err)
	}
	if !info.Mode().IsRegular() {
		return apperr.New(apperr.CodePolicyDenied, "invalid partial file")
	}
	size := info.Size()
	if size > 0 && rec.Offset == size && size <= m.maxBytes && (rec.Length == 0 || size <= rec.Length) && isStrongETag(rec.ETag) {
		return nil
	}
	return m.truncateTemp(rec)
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
	sum, size, err := hashFile(temp)
	if err != nil {
		return "", err
	}
	if size != rec.Offset || size != rec.Length {
		return "", apperr.New(apperr.CodeCorrupted, "download length changed before publication")
	}
	return sum, ctx.Err()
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
			if err := checkRegularFile(alt); err != nil {
				return *rec, err
			}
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
