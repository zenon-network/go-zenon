package common

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RingLogger defaults matching OWNERSHIP.tsv.
const (
	DefaultLogRingSlots     = 4096
	DefaultLogBufferSize    = 64 * 1024 // 64 KiB bufio.Writer
	DefaultLogFlushInterval = 250 * time.Millisecond

	maxPooledLogBufCap = 16 * 1024
	loggerClosedFlag   = int64(1) << 62
)

// Logger errors.
var (
	ErrInvalidLogLevel     = errors.New("invalid log level")
	ErrInvalidLoggerConfig = errors.New("invalid logger configuration")
)

// LogLevel represents structured log severity from most severe (LevelCrit) to
// most verbose (LevelDebug).
type LogLevel int32

const (
	LevelCrit  LogLevel = 0
	LevelError LogLevel = 1
	LevelWarn  LogLevel = 2
	LevelInfo  LogLevel = 3
	LevelDebug LogLevel = 4
)

// String returns the canonical lowercase level name.
func (l LogLevel) String() string {
	switch l {
	case LevelCrit:
		return "crit"
	case LevelError:
		return "error"
	case LevelWarn:
		return "warn"
	case LevelInfo:
		return "info"
	case LevelDebug:
		return "debug"
	default:
		return "unknown"
	}
}

// ParseLogLevel parses a level string ("crit", "error", "warn", "info", "debug")
// case-insensitively.
func ParseLogLevel(s string) (LogLevel, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "crit", "critical":
		return LevelCrit, nil
	case "error", "err":
		return LevelError, nil
	case "warn", "warning":
		return LevelWarn, nil
	case "info":
		return LevelInfo, nil
	case "debug":
		return LevelDebug, nil
	default:
		return LevelInfo, ErrInvalidLogLevel
	}
}

// Logger is the structured logging interface used by subsystems.
type Logger interface {
	Crit(msg string, keyvals ...any)
	Error(msg string, keyvals ...any)
	Warn(msg string, keyvals ...any)
	Info(msg string, keyvals ...any)
	Debug(msg string, keyvals ...any)
	With(keyvals ...any) Logger
}

// RingLoggerConfig configures a RingLogger instance. Zero values use defaults.
type RingLoggerConfig struct {
	Writer        io.Writer
	Level         LogLevel
	Clock         Clock
	Slots         int
	BufferSize    int
	FlushInterval time.Duration
}

type logRecord struct {
	buf     *[]byte
	level   LogLevel
	flushed chan struct{}
}

type logSlot struct {
	seq atomic.Uint64
	rec logRecord
}

type ringCore struct {
	level         atomic.Int32
	clock         Clock
	slots         []logSlot
	mask          uint64
	size          uint64
	head          atomic.Uint64
	_             [56]byte // cache-line padding separating head and tail
	tail          uint64
	_             [56]byte // cache-line padding separating tail and inflight
	inflight      atomic.Int64
	dropped       atomic.Uint64
	notify        chan struct{}
	stopCh        chan struct{}
	doneCh        chan struct{}
	closeOnce     sync.Once
	writeMu       sync.Mutex
	bw            *bufio.Writer
	flushInterval time.Duration
	bufPool       sync.Pool

	errMu   sync.Mutex
	lastErr error
}

// RingLogger is a lock-free MPSC ring-buffered async structured logger backed
// by a single background flusher goroutine with a 64 KiB bufio.Writer, a 250ms
// periodic flush ticker, and immediate synchronous flushes on ERROR and CRIT.
type RingLogger struct {
	core   *ringCore
	prefix []byte
}

// NewRingLogger creates a RingLogger with default 4096 slots, 64 KiB buffer,
// and 250ms flush ticker writing to w at level.
func NewRingLogger(w io.Writer, level LogLevel) *RingLogger {
	if w == nil {
		w = io.Discard
	}
	if level < LevelCrit || level > LevelDebug {
		level = LevelInfo
	}
	l, _ := NewRingLoggerWithConfig(RingLoggerConfig{
		Writer:        w,
		Level:         level,
		Clock:         RealClock{},
		Slots:         DefaultLogRingSlots,
		BufferSize:    DefaultLogBufferSize,
		FlushInterval: DefaultLogFlushInterval,
	})
	return l
}

// NewRingLoggerWithConfig creates a RingLogger from an explicit configuration.
func NewRingLoggerWithConfig(cfg RingLoggerConfig) (*RingLogger, error) {
	w := cfg.Writer
	if w == nil {
		w = io.Discard
	}
	if cfg.Level < LevelCrit || cfg.Level > LevelDebug {
		return nil, ErrInvalidLogLevel
	}
	clk := cfg.Clock
	if clk == nil {
		clk = RealClock{}
	}
	slots := cfg.Slots
	if slots == 0 {
		slots = DefaultLogRingSlots
	}
	if slots < 2 || (slots&(slots-1)) != 0 {
		return nil, ErrInvalidLoggerConfig
	}
	bufSize := cfg.BufferSize
	if bufSize == 0 {
		bufSize = DefaultLogBufferSize
	}
	if bufSize < 0 {
		return nil, ErrInvalidLoggerConfig
	}
	flushInterval := cfg.FlushInterval
	if flushInterval == 0 {
		flushInterval = DefaultLogFlushInterval
	}
	if flushInterval < 0 {
		return nil, ErrInvalidLoggerConfig
	}

	ring := make([]logSlot, slots)
	for i := range ring {
		ring[i].seq.Store(uint64(i))
	}

	c := &ringCore{
		clock:         clk,
		slots:         ring,
		mask:          uint64(slots - 1),
		size:          uint64(slots),
		notify:        make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		bw:            bufio.NewWriterSize(w, bufSize),
		flushInterval: flushInterval,
		bufPool: sync.Pool{
			New: func() any {
				b := make([]byte, 0, 256)
				return &b
			},
		},
	}
	c.level.Store(int32(cfg.Level))

	go c.flushLoop()

	return &RingLogger{core: c}, nil
}

// Level returns the current active log verbosity level.
func (l *RingLogger) Level() LogLevel {
	return LogLevel(l.core.level.Load())
}

// SetLevel atomically updates the active log verbosity level.
func (l *RingLogger) SetLevel(level LogLevel) {
	if level < LevelCrit || level > LevelDebug {
		return
	}
	l.core.level.Store(int32(level))
}

// Dropped returns the count of log entries dropped because the ring buffer was full.
func (l *RingLogger) Dropped() uint64 {
	return l.core.dropped.Load()
}

// With returns a child Logger sharing the same ring buffer and flusher with
// pre-formatted persistent structured key-value fields attached to every line.
func (l *RingLogger) With(keyvals ...any) Logger {
	return &subLogger{
		core:   l.core,
		prefix: appendFormattedFields(append([]byte(nil), l.prefix...), keyvals),
	}
}

// Crit logs a critical message and flushes immediately before returning.
func (l *RingLogger) Crit(msg string, keyvals ...any) {
	l.core.log(LevelCrit, l.prefix, msg, keyvals)
}

// Error logs an error message and flushes immediately before returning.
func (l *RingLogger) Error(msg string, keyvals ...any) {
	l.core.log(LevelError, l.prefix, msg, keyvals)
}

// Warn logs a warning message.
func (l *RingLogger) Warn(msg string, keyvals ...any) {
	l.core.log(LevelWarn, l.prefix, msg, keyvals)
}

// Info logs an informational message.
func (l *RingLogger) Info(msg string, keyvals ...any) {
	l.core.log(LevelInfo, l.prefix, msg, keyvals)
}

// Debug logs a debug message.
func (l *RingLogger) Debug(msg string, keyvals ...any) {
	l.core.log(LevelDebug, l.prefix, msg, keyvals)
}

// Log logs a message at an explicit level.
func (l *RingLogger) Log(level LogLevel, msg string, keyvals ...any) {
	l.core.log(level, l.prefix, msg, keyvals)
}

// Close stops accepting new entries, waits for all in-flight producers to
// publish their slots, drains every remaining entry to the buffered writer,
// flushes the writer, and waits for the background flusher goroutine to exit.
// Close is idempotent and safe for concurrent callers.
func (l *RingLogger) Close() error {
	c := l.core
	c.closeOnce.Do(func() {
		for {
			v := c.inflight.Load()
			if c.inflight.CompareAndSwap(v, v|loggerClosedFlag) {
				break
			}
		}
		for c.inflight.Load() != loggerClosedFlag {
			runtime.Gosched()
		}
		close(c.stopCh)
	})
	<-c.doneCh

	c.errMu.Lock()
	err := c.lastErr
	c.errMu.Unlock()
	return err
}

// subLogger shares the parent RingLogger's lock-free ring without owning Close.
type subLogger struct {
	core   *ringCore
	prefix []byte
}

func (s *subLogger) Crit(msg string, keyvals ...any)  { s.core.log(LevelCrit, s.prefix, msg, keyvals) }
func (s *subLogger) Error(msg string, keyvals ...any) { s.core.log(LevelError, s.prefix, msg, keyvals) }
func (s *subLogger) Warn(msg string, keyvals ...any)  { s.core.log(LevelWarn, s.prefix, msg, keyvals) }
func (s *subLogger) Info(msg string, keyvals ...any)  { s.core.log(LevelInfo, s.prefix, msg, keyvals) }
func (s *subLogger) Debug(msg string, keyvals ...any) { s.core.log(LevelDebug, s.prefix, msg, keyvals) }

func (s *subLogger) With(keyvals ...any) Logger {
	return &subLogger{
		core:   s.core,
		prefix: appendFormattedFields(append([]byte(nil), s.prefix...), keyvals),
	}
}

func (c *ringCore) enter() bool {
	for {
		v := c.inflight.Load()
		if v&loggerClosedFlag != 0 {
			return false
		}
		if c.inflight.CompareAndSwap(v, v+1) {
			return true
		}
	}
}

func (c *ringCore) leave() {
	c.inflight.Add(-1)
}

func (c *ringCore) log(level LogLevel, prefix []byte, msg string, keyvals []any) {
	if level < LevelCrit || level > LevelDebug {
		return
	}
	if int32(level) > c.level.Load() {
		return
	}
	flushed, enqueued := c.submit(level, prefix, msg, keyvals)
	if !enqueued {
		return
	}

	select {
	case c.notify <- struct{}{}:
	default:
	}

	if flushed != nil {
		select {
		case <-flushed:
		case <-c.doneCh:
		}
	}
}

func (c *ringCore) submit(level LogLevel, prefix []byte, msg string, keyvals []any) (flushed chan struct{}, enqueued bool) {
	if !c.enter() {
		return nil, false
	}
	defer c.leave()

	bp := c.bufPool.Get().(*[]byte)
	defer func() {
		if bp != nil {
			c.recycleBuf(bp)
		}
	}()

	ts := c.clock.Now().UTC()
	buf := (*bp)[:0]
	buf = ts.AppendFormat(buf, "2006-01-02T15:04:05.000000Z")
	buf = append(buf, " level="...)
	buf = append(buf, level.String()...)
	buf = append(buf, " msg="...)
	buf = appendLogValue(buf, msg)
	if len(prefix) > 0 {
		buf = append(buf, prefix...)
	}
	if len(keyvals) > 0 {
		buf = appendFormattedFields(buf, keyvals)
	}
	buf = append(buf, '\n')
	*bp = buf

	if level <= LevelError {
		flushed = make(chan struct{})
		if !c.enqueue(logRecord{
			buf:     bp,
			level:   level,
			flushed: flushed,
		}, false) {
			// Never silently drop ERROR or CRIT when the MPSC ring is saturated:
			// synchronously drain queued entries, write this record, and flush under writeMu.
			c.fallbackWriteAndFlush(*bp)
			return nil, false
		}
		bp = nil
		return flushed, true
	}

	if !c.enqueue(logRecord{
		buf:   bp,
		level: level,
	}, true) {
		return nil, false
	}
	bp = nil
	return nil, true
}

func (c *ringCore) enqueue(rec logRecord, countDrop bool) bool {
	for {
		pos := c.head.Load()
		slot := &c.slots[pos&c.mask]
		seq := slot.seq.Load()
		diff := int64(seq) - int64(pos)
		if diff == 0 {
			if c.head.CompareAndSwap(pos, pos+1) {
				slot.rec = rec
				slot.seq.Store(pos + 1)
				return true
			}
		} else if diff < 0 {
			if countDrop {
				c.dropped.Add(1)
			}
			return false
		}
	}
}

func (c *ringCore) dequeueLocked() (logRecord, bool) {
	pos := c.tail
	slot := &c.slots[pos&c.mask]
	seq := slot.seq.Load()
	if seq == pos+1 {
		rec := slot.rec
		slot.rec = logRecord{}
		slot.seq.Store(pos + c.size)
		c.tail = pos + 1
		return rec, true
	}
	return logRecord{}, false
}

func (c *ringCore) recycleBuf(bp *[]byte) {
	if bp == nil {
		return
	}
	if cap(*bp) <= maxPooledLogBufCap {
		*bp = (*bp)[:0]
		c.bufPool.Put(bp)
	}
}

func (c *ringCore) recordErr(err error) {
	if err == nil {
		return
	}
	c.errMu.Lock()
	if c.lastErr == nil {
		c.lastErr = err
	}
	c.errMu.Unlock()
}

func (c *ringCore) writeRecordLocked(rec logRecord) {
	if rec.buf != nil {
		if _, err := c.bw.Write(*rec.buf); err != nil {
			c.recordErr(err)
		}
		c.recycleBuf(rec.buf)
	}
	if rec.level <= LevelError {
		if err := c.bw.Flush(); err != nil {
			c.recordErr(err)
		}
		if rec.flushed != nil {
			close(rec.flushed)
		}
	}
}

func (c *ringCore) drainAvailableLocked() {
	for {
		rec, ok := c.dequeueLocked()
		if !ok {
			return
		}
		c.writeRecordLocked(rec)
	}
}

func (c *ringCore) fallbackWriteAndFlush(data []byte) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.drainAvailableLocked()
	if _, err := c.bw.Write(data); err != nil {
		c.recordErr(err)
	}
	if err := c.bw.Flush(); err != nil {
		c.recordErr(err)
	}
}

func (c *ringCore) flushLoop() {
	defer close(c.doneCh)
	ticker := time.NewTicker(c.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.notify:
			c.writeMu.Lock()
			c.drainAvailableLocked()
			c.writeMu.Unlock()
		case <-ticker.C:
			c.writeMu.Lock()
			c.drainAvailableLocked()
			if err := c.bw.Flush(); err != nil {
				c.recordErr(err)
			}
			c.writeMu.Unlock()
		case <-c.stopCh:
			// All producers have finished leaving before stopCh closed,
			// so every slot in [tail, head) is published.
			c.writeMu.Lock()
			target := c.head.Load()
			for c.tail < target {
				rec, ok := c.dequeueLocked()
				if !ok {
					runtime.Gosched()
					continue
				}
				c.writeRecordLocked(rec)
			}
			if err := c.bw.Flush(); err != nil {
				c.recordErr(err)
			}
			c.writeMu.Unlock()
			return
		}
	}
}

func appendFormattedFields(dst []byte, keyvals []any) []byte {
	for i := 0; i < len(keyvals); i += 2 {
		dst = append(dst, ' ')
		dst = appendLogKey(dst, keyvals[i])
		dst = append(dst, '=')
		if i+1 < len(keyvals) {
			dst = appendAnyValue(dst, keyvals[i+1])
		} else {
			dst = append(dst, "MISSING_VALUE"...)
		}
	}
	return dst
}

func appendLogKey(dst []byte, k any) []byte {
	s, ok := k.(string)
	if !ok {
		s = fmt.Sprint(k)
	}
	if s == "" {
		return append(dst, "EMPTY_KEY"...)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '=' || c == '"' || c >= 0x7f {
			return strconv.AppendQuote(dst, s)
		}
	}
	return append(dst, s...)
}

func appendAnyValue(dst []byte, v any) []byte {
	switch val := v.(type) {
	case nil:
		return append(dst, "null"...)
	case string:
		return appendLogValue(dst, val)
	case bool:
		return strconv.AppendBool(dst, val)
	case int:
		return strconv.AppendInt(dst, int64(val), 10)
	case int8:
		return strconv.AppendInt(dst, int64(val), 10)
	case int16:
		return strconv.AppendInt(dst, int64(val), 10)
	case int32:
		return strconv.AppendInt(dst, int64(val), 10)
	case int64:
		return strconv.AppendInt(dst, val, 10)
	case uint:
		return strconv.AppendUint(dst, uint64(val), 10)
	case uint8:
		return strconv.AppendUint(dst, uint64(val), 10)
	case uint16:
		return strconv.AppendUint(dst, uint64(val), 10)
	case uint32:
		return strconv.AppendUint(dst, uint64(val), 10)
	case uint64:
		return strconv.AppendUint(dst, val, 10)
	case float32:
		return strconv.AppendFloat(dst, float64(val), 'g', -1, 32)
	case float64:
		return strconv.AppendFloat(dst, val, 'g', -1, 64)
	case time.Duration:
		return appendLogValue(dst, val.String())
	case Uint256:
		return append(dst, val.String()...)
	case error:
		return appendLogValue(dst, val.Error())
	case fmt.Stringer:
		return appendLogValue(dst, val.String())
	default:
		return appendLogValue(dst, fmt.Sprint(v))
	}
}

func appendLogValue(dst []byte, s string) []byte {
	if s == "" {
		return append(dst, `""`...)
	}
	needsQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == '"' || c == '=' || c == '\\' || c >= 0x7f {
			needsQuote = true
			break
		}
	}
	if needsQuote {
		return strconv.AppendQuote(dst, s)
	}
	return append(dst, s...)
}
