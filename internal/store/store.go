package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/liria24/voicett/internal/pagecache"
	sqlite "modernc.org/sqlite"
)

func init() {
	// Enable Linux OFD file locks before opening any SQLite connection so reader/writer pools
	// in the same process never strip each other's POSIX fcntl record locks on descriptor close.
	_, _ = sqlite.OFDLocking(true)
}

type dbPair struct {
	writer *sql.DB
	reader *sql.DB
	path   string
}

type pendingCacheTouch struct {
	hits         int
	lastAccessed time.Time
}

const (
	mainCacheSizeKB     = -256 // ~256 KiB per conn
	mainMmapSizeBytes   = 0    // disable mmap so DB pages never pin cgroup file cache while idle
	mainReaderMaxConns  = 4
	audioCacheSizeKB    = -128 // ~128 KiB per conn
	audioReaderMaxConns = 4
	readerConnMaxIdle   = 30 * time.Second
)

// Store manages two separated SQLite databases (voicett.db and audio_cache.db),
// each split into a single-connection immediate-locking writer pool and a
// bounded query_only reader pool (up to 4 concurrent readers, 1 warm idle closed after 30s).
type Store struct {
	dataDir string
	main    dbPair
	cache   dbPair

	flushMu       sync.Mutex
	touchMu       sync.Mutex
	pendingTouch  map[string]pendingCacheTouch
	lastTouchSync map[[16]byte]time.Time
	touchFlushCh  chan struct{}
	touchStopCh   chan struct{}
	touchDoneCh   chan struct{}

	cacheKeysMu          sync.RWMutex
	knownCacheKeys       map[[16]byte]uint16
	knownCacheEntries    int
	maxAudioCacheEntries int
	audioCacheEvictions  atomic.Int64

	cacheReady      chan struct{}
	cacheErr        error
	cacheInitCancel context.CancelFunc

	closeOnce sync.Once
	closeErr  error
}

// OpenOption configures Store initialization behavior.
type OpenOption func(*openConfig)

type openConfig struct {
	asyncAudioCache bool
}

// WithAsyncAudioCache opens audio_cache.db and loads its prefix filter asynchronously
// after voicett.db is ready, allowing startup latency-sensitive callers (such as Gateway RESUME)
// to proceed in parallel without blocking on audio cache initialization.
func WithAsyncAudioCache() OpenOption {
	return func(c *openConfig) {
		c.asyncAudioCache = true
	}
}

// Open initializes voicett.db and audio_cache.db inside dataDir and runs startup migrations.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	return OpenWithOptions(ctx, dataDir)
}

// OpenWithOptions initializes voicett.db and audio_cache.db inside dataDir with optional settings.
func OpenWithOptions(ctx context.Context, dataDir string, opts ...OpenOption) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("store: dataDir must not be empty")
	}
	var cfg openConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("store: resolve dataDir: %w", err)
	}
	// Use 0710 (root:root, group traverse-only) so the unprivileged voicevox-go child
	// (UID 10001, GID 0) can traverse into <dataDir>/voicevox/models without being able
	// to list <dataDir> or read 0600 SQLite/handoff files.
	if err := os.MkdirAll(absDir, 0o710); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", absDir, err)
	}
	_ = os.Chmod(absDir, 0o710)

	mainPath := filepath.Join(absDir, "voicett.db")
	cachePath := filepath.Join(absDir, "audio_cache.db")

	mainPair, err := openPair(ctx, mainPath, migrateMainDB, mainCacheSizeKB, mainMmapSizeBytes, mainReaderMaxConns)
	if err != nil {
		return nil, fmt.Errorf("store: open voicett.db: %w", err)
	}

	s := &Store{
		dataDir:              absDir,
		main:                 mainPair,
		pendingTouch:         make(map[string]pendingCacheTouch),
		lastTouchSync:        make(map[[16]byte]time.Time),
		touchFlushCh:         make(chan struct{}, 1),
		touchStopCh:          make(chan struct{}),
		touchDoneCh:          make(chan struct{}),
		knownCacheKeys:       make(map[[16]byte]uint16),
		maxAudioCacheEntries: MaxAudioCacheEntries,
		cacheReady:           make(chan struct{}),
	}

	if cfg.asyncAudioCache {
		initCtx, initCancel := context.WithTimeout(context.Background(), 30*time.Second)
		s.cacheInitCancel = initCancel
		go func() {
			defer initCancel()
			defer close(s.cacheReady)
			cachePair, err := openPair(initCtx, cachePath, migrateAudioCacheDB, audioCacheSizeKB, 0, audioReaderMaxConns)
			if err != nil {
				s.cacheErr = fmt.Errorf("store: open audio_cache.db: %w", err)
				slog.Default().Error("async audio_cache.db open failed", slog.Any("err", s.cacheErr))
				return
			}
			s.cache = cachePair
			if err := s.loadKnownCacheKeys(initCtx); err != nil {
				_ = closePair(context.Background(), &s.cache)
				s.cache = dbPair{}
				s.cacheErr = fmt.Errorf("store: load audio cache keys: %w", err)
				slog.Default().Error("async audio_cache.db key scan failed", slog.Any("err", s.cacheErr))
				return
			}
		}()
		go s.runTouchFlusher()
		return s, nil
	}

	cachePair, err := openPair(ctx, cachePath, migrateAudioCacheDB, audioCacheSizeKB, 0, audioReaderMaxConns)
	if err != nil {
		_ = closePair(ctx, &mainPair)
		return nil, fmt.Errorf("store: open audio_cache.db: %w", err)
	}
	s.cache = cachePair
	if err := s.loadKnownCacheKeys(ctx); err != nil {
		_ = closePair(ctx, &cachePair)
		_ = closePair(ctx, &mainPair)
		return nil, fmt.Errorf("store: load audio cache keys: %w", err)
	}
	close(s.cacheReady)
	go s.runTouchFlusher()
	return s, nil
}

func (s *Store) waitCacheReady(ctx context.Context) error {
	if s == nil {
		return errors.New("store: nil store")
	}
	if s.cacheReady != nil {
		select {
		case <-s.cacheReady:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.cacheErr
}

func (s *Store) runTouchFlusher() {
	defer close(s.touchDoneCh)
	for {
		select {
		case <-s.touchStopCh:
			return
		case <-s.touchFlushCh:
			fCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.flushPendingCacheTouches(fCtx)
			cancel()
		}
	}
}

func openPair(ctx context.Context, dbPath string, migrateFn func(context.Context, *sql.DB) error, cacheSizeKB, mmapSizeBytes, readerMaxConns int) (dbPair, error) {
	writerDSN := buildSQLiteDSNWithOptions(dbPath, true, cacheSizeKB, mmapSizeBytes)
	writer, err := sql.Open("sqlite", writerDSN)
	if err != nil {
		return dbPair{}, fmt.Errorf("open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxIdleTime(60 * time.Second)

	if err := writer.PingContext(ctx); err != nil {
		_ = writer.Close()
		return dbPair{}, fmt.Errorf("ping writer: %w", err)
	}
	if err := migrateFn(ctx, writer); err != nil {
		_ = writer.Close()
		return dbPair{}, fmt.Errorf("migrate: %w", err)
	}
	_, _ = writer.ExecContext(ctx, "PRAGMA optimize;")

	readerDSN := buildSQLiteDSNWithOptions(dbPath, false, cacheSizeKB, mmapSizeBytes)
	reader, err := sql.Open("sqlite", readerDSN)
	if err != nil {
		_ = writer.Close()
		return dbPair{}, fmt.Errorf("open reader: %w", err)
	}
	reader.SetMaxOpenConns(readerMaxConns)
	reader.SetMaxIdleConns(1)
	reader.SetConnMaxIdleTime(readerConnMaxIdle)

	if err := reader.PingContext(ctx); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return dbPair{}, fmt.Errorf("ping reader: %w", err)
	}
	tightenSQLiteFilePerms(dbPath)

	return dbPair{
		writer: writer,
		reader: reader,
		path:   dbPath,
	}, nil
}

func tightenSQLiteFilePerms(dbPath string) {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
}

func buildSQLiteDSN(dbPath string, isWriter bool) string {
	return buildSQLiteDSNWithCache(dbPath, isWriter, mainCacheSizeKB)
}

func buildSQLiteDSNWithCache(dbPath string, isWriter bool, cacheSizeKB int) string {
	return buildSQLiteDSNWithOptions(dbPath, isWriter, cacheSizeKB, 0)
}

func buildSQLiteDSNWithOptions(dbPath string, isWriter bool, cacheSizeKB, mmapSizeBytes int) string {
	slash := filepath.ToSlash(dbPath)
	// Ensure Windows drive paths become valid SQLite file URIs (e.g. file:///E:/path/db).
	u := url.URL{
		Scheme: "file",
		Path:   "/" + strings.TrimPrefix(slash, "/"),
	}
	q := url.Values{}
	if isWriter {
		q.Add("_txlock", "immediate")
	}
	// Configure busy_timeout BEFORE journal_mode(WAL) so initial WAL transition respects the lock wait.
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "journal_size_limit(16777216)")
	q.Add("_pragma", "auto_vacuum(INCREMENTAL)")
	if cacheSizeKB != 0 {
		q.Add("_pragma", fmt.Sprintf("cache_size(%d)", cacheSizeKB))
	}
	if mmapSizeBytes > 0 {
		q.Add("_pragma", fmt.Sprintf("mmap_size(%d)", mmapSizeBytes))
	}
	if !isWriter {
		q.Add("_pragma", "query_only(ON)")
	}
	return u.String() + "?" + q.Encode()
}

// MainReader returns the read-only pool for voicett.db.
func (s *Store) MainReader() *sql.DB {
	return s.main.reader
}

// MainWriter returns the single-connection writer pool for voicett.db.
func (s *Store) MainWriter() *sql.DB {
	return s.main.writer
}

// CacheReader returns the read-only pool for audio_cache.db (nil if async open failed).
func (s *Store) CacheReader() *sql.DB {
	if s.cacheReady != nil {
		<-s.cacheReady
	}
	return s.cache.reader
}

// CacheWriter returns the single-connection writer pool for audio_cache.db (nil if async open failed).
func (s *Store) CacheWriter() *sql.DB {
	if s.cacheReady != nil {
		<-s.cacheReady
	}
	return s.cache.writer
}

// IdleMaintenance flushes buffered cache hit touches, runs passive WAL checkpoints,
// incremental vacuum, and PRAGMA shrink_memory on both SQLite writers, and advises the
// Linux kernel to drop clean file page cache for the database and WAL files.
func (s *Store) IdleMaintenance(ctx context.Context) {
	if s == nil {
		return
	}
	pairs := []*dbPair{&s.main}
	if s.waitCacheReady(ctx) == nil {
		_ = s.flushPendingCacheTouches(ctx)
		pairs = append(pairs, &s.cache)
	}
	for _, pair := range pairs {
		if pair.writer != nil {
			_, _ = pair.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);")
			_, _ = pair.writer.ExecContext(ctx, "PRAGMA incremental_vacuum(64);")
			_, _ = pair.writer.ExecContext(ctx, "PRAGMA shrink_memory;")
		}
		if pair.path != "" {
			pagecache.EvictFile(pair.path, true)
			pagecache.EvictFile(pair.path+"-wal", true)
		}
	}
}

// Close flushes pending audio cache hit metadata, closes reader pools,
// runs PRAGMA wal_checkpoint(TRUNCATE) on both writers, and closes writer pools.
func (s *Store) Close(ctx context.Context) error {
	s.closeOnce.Do(func() {
		if s.cacheInitCancel != nil {
			s.cacheInitCancel()
		}
		if s.touchStopCh != nil {
			close(s.touchStopCh)
			<-s.touchDoneCh
		}
		var errs []error
		if s.cacheReady != nil {
			<-s.cacheReady
		}
		if s.cacheErr == nil && s.cache.writer != nil {
			if err := s.flushPendingCacheTouches(ctx); err != nil {
				errs = append(errs, fmt.Errorf("audio_cache.db flush touches: %w", err))
			}
		}
		if err := closePair(ctx, &s.main); err != nil {
			errs = append(errs, fmt.Errorf("voicett.db: %w", err))
		}
		if s.cacheErr == nil {
			if err := closePair(ctx, &s.cache); err != nil {
				errs = append(errs, fmt.Errorf("audio_cache.db: %w", err))
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

func closePair(ctx context.Context, pair *dbPair) error {
	var errs []error
	if pair.reader != nil {
		if err := pair.reader.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close reader: %w", err))
		}
	}
	if pair.writer != nil {
		_, _ = pair.writer.ExecContext(ctx, "PRAGMA optimize;")
		if _, err := pair.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);"); err != nil {
			errs = append(errs, fmt.Errorf("wal_checkpoint: %w", err))
		}
		tightenSQLiteFilePerms(pair.path)
		if err := pair.writer.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close writer: %w", err))
		}
	}
	return errors.Join(errs...)
}

func withImmediateTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
