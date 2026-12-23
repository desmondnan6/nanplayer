package logging

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// Guard runs fn and, on panic, writes one Error record (with stack)
// and swallows the panic so the goroutine ends without taking the
// app down (docs/logging.md §4). Wrap self-started goroutines:
//
//	go logging.Guard("proxy", func() { ... })
func Guard(name string, fn func()) {
	defer Recover(name, nil)
	fn()
}

// Recover is deferred by tasks that must report failure to a waiting caller.
// It keeps the panic details in the local log and returns only the task name.
func Recover(name string, err *error) {
	if r := recover(); r != nil {
		if err != nil {
			*err = fmt.Errorf("%s: background task interrupted", name)
		}
		Error(context.Background(), "panic", panicAttrs(name, r)...)
	}
}

func panicAttrs(name string, r any) []slog.Attr {
	return []slog.Attr{
		slog.String("goroutine", name),
		slog.String("panic", SanitizeText(fmt.Sprint(r))),
		slog.String("stack", SanitizeText(string(debug.Stack()))),
	}
}

// Crash is deferred at the top of main: on panic it writes one Error
// record synchronously, flushes, then re-panics with the original
// value — the crash is never swallowed (§4).
//
//	defer logging.Crash()
func Crash() {
	r := recover()
	if r == nil {
		return
	}
	globalMu.RLock()
	f := global
	globalMu.RUnlock()
	if f != nil {
		f.writeSync(slog.LevelError, "panic",
			slog.String("panic", SanitizeText(fmt.Sprint(r))),
			slog.String("stack", SanitizeText(string(debug.Stack()))),
		)
	}
	panic(r)
}

// writeSync formats and writes one record directly to the current
// file, bypassing the queue; used on the crash path where the
// process is about to die.
func (f *facade) writeSync(level slog.Level, msg string, attrs ...slog.Attr) {
	var buf = &syncBuffer{}
	jh := slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	sanitized := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		sanitized[i] = sanitizeAttr(a)
	}
	rec := slog.NewRecord(time.Now(), level, SanitizeText(msg), 0)
	rec.AddAttrs(sanitized...)
	if err := jh.Handle(context.Background(), rec); err != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file != nil {
		f.file.Write(buf.Bytes())
		f.file.Sync()
	}
}

type syncBuffer struct{ b []byte }

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.b = append(s.b, p...)
	return len(p), nil
}

func (s *syncBuffer) Bytes() []byte { return s.b }
