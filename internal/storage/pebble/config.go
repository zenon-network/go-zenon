package pebble

import (
	"fmt"
	"runtime"

	cpebble "github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/bloom"
	"github.com/cockroachdb/pebble/v2/vfs"
)

const (
	// DefaultMemTableSize is 64 MiB per memtable (spec/02 §4.1).
	DefaultMemTableSize uint64 = 64 << 20
	// DefaultMemTableStopWritesThreshold allows up to 4 queued memtables (256 MiB burst).
	DefaultMemTableStopWritesThreshold = 4
	// DefaultL0CompactionThreshold triggers L0 compaction at 4 overlapping runs.
	DefaultL0CompactionThreshold = 4
	// DefaultL0StopWritesThreshold pauses writes only at 24 L0 runs.
	DefaultL0StopWritesThreshold = 24
	// DefaultMaxOpenFiles is the SSTable file descriptor budget (2048).
	DefaultMaxOpenFiles = 2048
	// DefaultBloomBitsPerKey configures 10-bit split-block Bloom filters (~0.8% FPR) on L0..L6.
	DefaultBloomBitsPerKey = 10
	// MinConcurrentCompactions is the lower bound of DefaultMaxConcurrentCompactions.
	MinConcurrentCompactions = 2
	// MaxConcurrentCompactions is the upper bound of DefaultMaxConcurrentCompactions.
	MaxConcurrentCompactions = 8
)

// DefaultMaxConcurrentCompactions returns clamp(runtime.NumCPU()/2, 2, 8) per spec/02 §4.1.
func DefaultMaxConcurrentCompactions() int {
	n := runtime.NumCPU() / 2
	if n < MinConcurrentCompactions {
		return MinConcurrentCompactions
	}
	if n > MaxConcurrentCompactions {
		return MaxConcurrentCompactions
	}
	return n
}

// Config configures a Pebble v2 storage instance.
type Config struct {
	SharedCache                 *SharedCache
	CacheSizeBytes              int64
	MaxConcurrentCompactions    int
	MemTableSize                uint64
	MemTableStopWritesThreshold int
	L0CompactionThreshold       int
	L0StopWritesThreshold       int
	MaxOpenFiles                int
	BloomBitsPerKey             int
	DisableWAL                  bool
	ReadOnly                    bool
	ErrorIfNotExists            bool
	Logger                      cpebble.Logger
}

// DefaultConfig returns the spec/02 §4.1 production Pebble v2 configuration.
func DefaultConfig(shared *SharedCache) Config {
	return Config{
		SharedCache:                 shared,
		CacheSizeBytes:              DefaultSharedCacheBytes,
		MaxConcurrentCompactions:    DefaultMaxConcurrentCompactions(),
		MemTableSize:                DefaultMemTableSize,
		MemTableStopWritesThreshold: DefaultMemTableStopWritesThreshold,
		L0CompactionThreshold:       DefaultL0CompactionThreshold,
		L0StopWritesThreshold:       DefaultL0StopWritesThreshold,
		MaxOpenFiles:                DefaultMaxOpenFiles,
		BloomBitsPerKey:             DefaultBloomBitsPerKey,
	}
}

type noopLogger struct{}

func (noopLogger) Infof(string, ...interface{})  {}
func (noopLogger) Errorf(string, ...interface{}) {}
func (noopLogger) Fatalf(format string, args ...interface{}) {
	panic(fmt.Sprintf("pebble fatal: "+format, args...))
}

// FuncLogger adapts function callbacks to cpebble.Logger so callers (such as
// internal/node) can route Pebble info/error/fatal logs into RingLogger and
// daemon fail-stop hooks. Fatalf always panics fail-closed after invoking
// Fatal (or Error when Fatal is nil) if the hook returns normally.
type FuncLogger struct {
	Info  func(format string, args ...interface{})
	Error func(format string, args ...interface{})
	Fatal func(format string, args ...interface{})
}

var _ cpebble.Logger = FuncLogger{}

// Infof forwards informational messages to l.Info when non-nil.
func (l FuncLogger) Infof(format string, args ...interface{}) {
	if l.Info != nil {
		l.Info(format, args...)
	}
}

// Errorf forwards error messages to l.Error when non-nil.
func (l FuncLogger) Errorf(format string, args ...interface{}) {
	if l.Error != nil {
		l.Error(format, args...)
	}
}

// Fatalf invokes l.Fatal (or l.Error if l.Fatal is nil) and then panics
// fail-closed so Pebble never resumes execution on corrupt state.
func (l FuncLogger) Fatalf(format string, args ...interface{}) {
	if l.Fatal != nil {
		l.Fatal(format, args...)
	} else if l.Error != nil {
		l.Error(format, args...)
	}
	panic(fmt.Sprintf("pebble fatal: "+format, args...))
}

func buildPebbleOptions(cfg Config, memFS bool) (*cpebble.Options, func(), error) {
	if cfg.MaxConcurrentCompactions <= 0 {
		cfg.MaxConcurrentCompactions = DefaultMaxConcurrentCompactions()
	}
	if cfg.MemTableSize == 0 {
		cfg.MemTableSize = DefaultMemTableSize
	}
	if cfg.MemTableStopWritesThreshold <= 0 {
		cfg.MemTableStopWritesThreshold = DefaultMemTableStopWritesThreshold
	}
	if cfg.L0CompactionThreshold <= 0 {
		cfg.L0CompactionThreshold = DefaultL0CompactionThreshold
	}
	if cfg.L0StopWritesThreshold <= 0 {
		cfg.L0StopWritesThreshold = DefaultL0StopWritesThreshold
	}
	if cfg.MaxOpenFiles <= 0 {
		cfg.MaxOpenFiles = DefaultMaxOpenFiles
	}
	if cfg.BloomBitsPerKey <= 0 {
		cfg.BloomBitsPerKey = DefaultBloomBitsPerKey
	}

	maxComp := cfg.MaxConcurrentCompactions
	logger := cfg.Logger
	if logger == nil {
		logger = noopLogger{}
	}

	opts := &cpebble.Options{
		CompactionConcurrencyRange:  func() (int, int) { return maxComp, maxComp },
		MemTableSize:                cfg.MemTableSize,
		MemTableStopWritesThreshold: cfg.MemTableStopWritesThreshold,
		L0CompactionThreshold:       cfg.L0CompactionThreshold,
		L0StopWritesThreshold:       cfg.L0StopWritesThreshold,
		MaxOpenFiles:                cfg.MaxOpenFiles,
		DisableWAL:                  cfg.DisableWAL,
		ReadOnly:                    cfg.ReadOnly,
		ErrorIfNotExists:            cfg.ErrorIfNotExists,
		Logger:                      logger,
	}
	fileCacheShards := runtime.GOMAXPROCS(0)
	if fileCacheShards < 16 {
		fileCacheShards = 16
	}
	opts.Experimental.FileCacheShards = fileCacheShards

	var cleanup func()
	if cfg.SharedCache != nil {
		rawCache, err := cfg.SharedCache.borrowRef()
		if err != nil {
			return nil, nil, err
		}
		opts.Cache = rawCache
		cleanup = rawCache.Unref
	} else {
		cacheBytes := cfg.CacheSizeBytes
		if cacheBytes <= 0 {
			cacheBytes = DefaultSharedCacheBytes
		}
		opts.CacheSize = cacheBytes
		cleanup = func() {}
	}

	if memFS {
		opts.FS = vfs.NewMem()
	}

	// Configure mandatory 10-bit split-block Bloom filters across all levels L0..L6.
	// Pebble v2 caches index and filter blocks directly inside the sharded block cache.
	fp := bloom.FilterPolicy(cfg.BloomBitsPerKey)
	for i := range opts.Levels {
		opts.Levels[i].FilterPolicy = fp
		opts.Levels[i].FilterType = cpebble.TableFilter
	}

	opts.EnsureDefaults()
	if err := opts.Validate(); err != nil {
		cleanup()
		return nil, nil, err
	}
	return opts, cleanup, nil
}
