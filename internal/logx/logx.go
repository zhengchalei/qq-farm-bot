// Package logx provides the timestamped, module-tagged logger shared by all farmd packages.
// Besides console output it fans every entry out to registered global listeners and to an
// optional per-logger sink, so the multi-account web console can keep one bounded log ring per
// account plus a global ring without changing any call sites.
package logx

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// Entry is one structured log line delivered to listeners and account log rings.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Tag     string    `json:"tag"`
	Message string    `json:"message"`
}

// levelOrder ranks levels for filtering against LOG_LEVEL.
var levelOrder = map[string]int{"debug": 10, "info": 20, "warn": 30, "error": 40}

var (
	listenersMu sync.RWMutex
	listeners   = map[int]func(Entry){}
	listenerSeq int
)

// threshold resolves the console verbosity from LOG_LEVEL once at package init.
var threshold = resolveThreshold()

// resolveThreshold falls back to info for empty or unknown LOG_LEVEL values.
func resolveThreshold() int {
	if level, ok := levelOrder[strings.ToLower(strings.TrimSpace(os.Getenv("LOG_LEVEL")))]; ok {
		return level
	}
	return levelOrder["info"]
}

// AddListener registers fn for every emitted entry and returns an unsubscribe function.
func AddListener(fn func(Entry)) (unsubscribe func()) {
	listenersMu.Lock()
	listenerSeq++
	id := listenerSeq
	listeners[id] = fn
	listenersMu.Unlock()
	return func() {
		listenersMu.Lock()
		delete(listeners, id)
		listenersMu.Unlock()
	}
}

// Deliver sends an already-built entry to global listeners and the console when the level passes.
func Deliver(entry Entry) {
	listenersMu.RLock()
	for _, fn := range listeners {
		func() {
			defer func() { _ = recover() }()
			fn(entry)
		}()
	}
	listenersMu.RUnlock()
	if levelOrder[entry.Level] < threshold {
		return
	}
	line := fmt.Sprintf("[%s] [%s] %s", entry.Time.Format("15:04:05"), entry.Tag, entry.Message)
	if entry.Level == "warn" || entry.Level == "error" {
		fmt.Fprintln(os.Stderr, line)
	} else {
		fmt.Println(line)
	}
}

// Logger writes entries prefixed with a fixed component tag and optional per-logger sink.
type Logger struct {
	tag  string
	sink func(Entry)
}

// New returns a logger bound to tag such as "network" or "auto".
func New(tag string) *Logger { return &Logger{tag: tag} }

// NewWithSink returns a logger whose entries are also delivered to sink before global fan-out.
func NewWithSink(tag string, sink func(Entry)) *Logger {
	return &Logger{tag: tag, sink: sink}
}

// logf builds one entry, feeds the per-logger sink, then delivers it globally.
func (l *Logger) logf(level, format string, args ...any) {
	entry := Entry{Time: time.Now(), Level: level, Tag: l.tag, Message: fmt.Sprintf(format, args...)}
	if l.sink != nil {
		func() {
			defer func() { _ = recover() }()
			l.sink(entry)
		}()
	}
	Deliver(entry)
}

// Debugf logs a debug-level formatted message.
func (l *Logger) Debugf(format string, args ...any) { l.logf("debug", format, args...) }

// Infof logs an info-level formatted message.
func (l *Logger) Infof(format string, args ...any) { l.logf("info", format, args...) }

// Warnf logs a warning-level formatted message.
func (l *Logger) Warnf(format string, args ...any) { l.logf("warn", format, args...) }

// Errorf logs an error-level formatted message.
func (l *Logger) Errorf(format string, args ...any) { l.logf("error", format, args...) }
