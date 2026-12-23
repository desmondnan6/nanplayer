// Package logging is the mobile log facade frozen in docs/logging.md:
// slog JSON lines to a file in the app-private logs/ directory, async
// bounded queue, daily rotation, redaction helpers, crash capture.
// No telemetry: logs never leave the device.
package logging

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LevelSettingKey is the settings-table key for the log level
// (docs/logging.md §6); v1 has no settings UI entry for it.
const LevelSettingKey = "log.level"

// Defaults frozen in docs/logging.md §3.
const (
	defaultMaxFileBytes  = 5 << 20  // 5 MiB per file segment
	defaultMaxTotalBytes = 20 << 20 // ~20 MiB total ceiling
	defaultRetainDays    = 7
	defaultQueueCap      = 1024
)

// Options controls level and (for tests) rotation limits. The zero
// value walks the frozen defaults.
type Options struct {
	Level slog.Level // default Info

	maxFileBytes  int64
	maxTotalBytes int64
	retainDays    int
	queueCap      int
	now           func() time.Time
}

func (o *Options) withDefaults() {
	if o.maxFileBytes <= 0 {
		o.maxFileBytes = defaultMaxFileBytes
	}
	if o.maxTotalBytes <= 0 {
		o.maxTotalBytes = defaultMaxTotalBytes
	}
	if o.retainDays <= 0 {
		o.retainDays = defaultRetainDays
	}
	if o.queueCap <= 0 {
		o.queueCap = defaultQueueCap
	}
	if o.now == nil {
		o.now = time.Now
	}
}

// ParseLevel maps a settings log.level value to a slog.Level;
// unknown values fall back to Info.
func ParseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

type entry struct {
	level slog.Level
	line  []byte
}

type facade struct {
	opts   Options
	dir    string
	logger *slog.Logger

	mu      sync.Mutex
	cond    *sync.Cond
	queue   []entry
	dropped int64
	closed  bool

	file    *os.File
	fileDay string
	seg     int
	size    int64

	done chan struct{}
}

var (
	globalMu sync.RWMutex
	global   *facade
)

// Init opens the log directory, starts the async writer goroutine and
// runs retention cleanup. Call once at app start. A failure to create
// the directory or first file is returned; after Init, write failures
// degrade silently (docs/logging.md §7).
func Init(dir string, opts Options) error {
	opts.withDefaults()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("logging: create dir: %w", err)
	}
	f := &facade{opts: opts, dir: dir, done: make(chan struct{})}
	f.cond = sync.NewCond(&f.mu)
	f.logger = slog.New(&handler{f: f})
	if err := f.openFor(opts.now()); err != nil {
		return err
	}
	f.cleanup()
	go f.writeLoop()

	globalMu.Lock()
	old := global
	global = f
	globalMu.Unlock()
	if old != nil {
		old.Close()
	}
	return nil
}

// Close flushes the queue and closes the current file.
func Close() {
	globalMu.RLock()
	f := global
	globalMu.RUnlock()
	if f != nil {
		f.Close()
	}
}

func (f *facade) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	dropped := f.dropped
	f.cond.Broadcast()
	f.mu.Unlock()
	<-f.done
	if dropped > 0 {
		// Best effort final note; the writer is gone, write directly.
		f.mu.Lock()
		if f.file != nil {
			fmt.Fprintf(f.file, "{\"level\":\"WARN\",\"msg\":\"log entries dropped\",\"dropped\":%d}\n", dropped)
			f.file.Close()
			f.file = nil
		}
		f.mu.Unlock()
		return
	}
	f.mu.Lock()
	if f.file != nil {
		f.file.Close()
		f.file = nil
	}
	f.mu.Unlock()
}

// Logger returns the facade logger for existing injection points
// (httpx TracingOptions.Logger). Business code uses the level funcs.
func Logger() *slog.Logger {
	globalMu.RLock()
	f := global
	globalMu.RUnlock()
	if f == nil {
		return slog.New(slog.DiscardHandler)
	}
	return f.logger
}

func Debug(ctx context.Context, msg string, attrs ...slog.Attr) {
	log(ctx, slog.LevelDebug, msg, attrs)
}
func Info(ctx context.Context, msg string, attrs ...slog.Attr) { log(ctx, slog.LevelInfo, msg, attrs) }
func Warn(ctx context.Context, msg string, attrs ...slog.Attr) { log(ctx, slog.LevelWarn, msg, attrs) }
func Error(ctx context.Context, msg string, attrs ...slog.Attr) {
	log(ctx, slog.LevelError, msg, attrs)
}

func log(ctx context.Context, level slog.Level, msg string, attrs []slog.Attr) {
	if ctx == nil {
		ctx = context.Background()
	}
	Logger().LogAttrs(ctx, level, msg, attrs...)
}

// handler formats records as JSON (same shape as desktop httpx) and
// enqueues them; it never blocks the caller on disk I/O.
type handler struct {
	f     *facade
	attrs []slog.Attr
	group string
}

func (h *handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.f.opts.Level
}

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	// Last-chance redaction scan before anything reaches disk (§5.4).
	r.Message = SanitizeText(r.Message)
	attrs := make([]slog.Attr, 0, len(h.attrs)+r.NumAttrs())
	attrs = append(attrs, h.attrs...)
	r.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, sanitizeAttr(a))
		return true
	})
	rec := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	rec.AddAttrs(attrs...)

	var buf bytes.Buffer
	jh := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	if err := jh.Handle(context.Background(), rec); err != nil {
		return nil // logging must never fail the caller
	}
	h.f.enqueue(entry{level: r.Level, line: buf.Bytes()})
	return nil
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	nh := *h
	nh.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &nh
}

func (h *handler) WithGroup(name string) slog.Handler {
	nh := *h
	nh.group = name
	return &nh
}

func (f *facade) enqueue(e entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	if len(f.queue) >= f.opts.queueCap {
		if e.level < slog.LevelWarn {
			f.dropped++
			return
		}
		// Keep Warn/Error: evict the oldest queued entry.
		f.queue = f.queue[1:]
		f.dropped++
	}
	f.queue = append(f.queue, e)
	f.cond.Signal()
}

func (f *facade) writeLoop() {
	defer close(f.done)
	defer func() {
		if r := recover(); r != nil {
			// The writer cannot enqueue its own failure. Use the open file
			// directly before marking the queue closed.
			f.writeSync(slog.LevelError, "panic", panicAttrs("logWriter", r)...)
			f.mu.Lock()
			f.closed = true
			f.queue = nil
			if f.file != nil {
				f.file.Close()
				f.file = nil
			}
			f.mu.Unlock()
		}
	}()
	for {
		f.mu.Lock()
		for len(f.queue) == 0 && !f.closed {
			f.cond.Wait()
		}
		if len(f.queue) == 0 && f.closed {
			f.mu.Unlock()
			return
		}
		e := f.queue[0]
		f.queue = f.queue[1:]
		f.mu.Unlock()
		f.writeEntry(e)
	}
}

func (f *facade) writeEntry(e entry) {
	now := f.opts.now()
	if day := now.Format("2006-01-02"); day != f.fileDay {
		if err := f.openFor(now); err != nil {
			return // silent degrade
		}
		f.cleanup()
	}
	if f.file == nil {
		return
	}
	if f.size > 0 && f.size+int64(len(e.line)) > f.opts.maxFileBytes {
		if err := f.rollSegment(); err != nil {
			return
		}
	}
	n, err := f.file.Write(e.line)
	if err != nil {
		return // silent degrade
	}
	f.size += int64(n)
}

func (f *facade) openFor(now time.Time) error {
	day := now.Format("2006-01-02")
	if f.file != nil {
		f.file.Close()
		f.file = nil
	}
	// Resume at the highest existing segment for the day.
	seg := 0
	for {
		if _, err := os.Stat(filepath.Join(f.dir, segmentName(day, seg+1))); err != nil {
			break
		}
		seg++
	}
	path := filepath.Join(f.dir, segmentName(day, seg))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("logging: open file: %w", err)
	}
	st, err := file.Stat()
	if err == nil {
		f.size = st.Size()
	}
	f.file = file
	f.fileDay = day
	f.seg = seg
	return nil
}

func (f *facade) rollSegment() error {
	f.file.Close()
	f.file = nil
	f.seg++
	path := filepath.Join(f.dir, segmentName(f.fileDay, f.seg))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.file = file
	f.size = 0
	return nil
}

func segmentName(day string, seg int) string {
	if seg == 0 {
		return "xiaomu-" + day + ".log"
	}
	return fmt.Sprintf("xiaomu-%s.%d.log", day, seg)
}

// cleanup removes files older than the retention window and, if the
// total still exceeds the ceiling, the oldest files first.
func (f *facade) cleanup() {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return
	}
	type logFile struct {
		name string
		day  string
		seg  int
		size int64
	}
	var files []logFile
	for _, e := range entries {
		day, seg, ok := parseLogName(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, logFile{e.Name(), day, seg, info.Size()})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].day != files[j].day {
			return files[i].day < files[j].day
		}
		return files[i].seg < files[j].seg
	})
	cutoff := f.opts.now().AddDate(0, 0, -(f.opts.retainDays - 1)).Format("2006-01-02")
	var total int64
	for _, lf := range files {
		total += lf.size
	}
	current := ""
	if f.file != nil {
		current = segmentName(f.fileDay, f.seg)
	}
	for _, lf := range files {
		if lf.name == current {
			continue
		}
		if lf.day < cutoff || total > f.opts.maxTotalBytes {
			if err := os.Remove(filepath.Join(f.dir, lf.name)); err == nil {
				total -= lf.size
			}
		}
	}
}

func parseLogName(name string) (day string, seg int, ok bool) {
	if !strings.HasPrefix(name, "xiaomu-") || !strings.HasSuffix(name, ".log") {
		return "", 0, false
	}
	core := strings.TrimSuffix(strings.TrimPrefix(name, "xiaomu-"), ".log")
	if len(core) == len("2006-01-02") {
		return core, 0, true
	}
	// xiaomu-YYYY-MM-DD.N.log
	if len(core) > len("2006-01-02")+1 && core[len("2006-01-02")] == '.' {
		n := 0
		for _, c := range core[len("2006-01-02")+1:] {
			if c < '0' || c > '9' {
				return "", 0, false
			}
			n = n*10 + int(c-'0')
		}
		return core[:len("2006-01-02")], n, true
	}
	return "", 0, false
}
