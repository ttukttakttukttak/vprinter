package logger

import (
	"fmt"
	"log"
	"sync"
	"time"
)

// Entry represents a single log line stored in the ring buffer.
type Entry struct {
	ID        int64  `json:"id"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"level"`
	Category  string `json:"category"`
	Message   string `json:"message"`
}

// Logger is a thread-safe in-memory ring-buffer logger that also writes to standard log.
type Logger struct {
	mu      sync.RWMutex
	entries []Entry
	maxSize int
	nextID  int64
}

// New creates a Logger retaining up to maxSize recent entries.
func New(maxSize int) *Logger {
	if maxSize <= 0 {
		maxSize = 500
	}
	return &Logger{
		entries: make([]Entry, 0, maxSize),
		maxSize: maxSize,
	}
}

func (l *Logger) add(level, category, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	now := time.Now().Format("2006-01-02 15:04:05")

	l.mu.Lock()
	l.nextID++
	entry := Entry{
		ID:        l.nextID,
		Timestamp: now,
		Level:     level,
		Category:  category,
		Message:   msg,
	}
	if len(l.entries) >= l.maxSize {
		copy(l.entries, l.entries[1:])
		l.entries[len(l.entries)-1] = entry
	} else {
		l.entries = append(l.entries, entry)
	}
	l.mu.Unlock()

	log.Printf("[%s] [%s] %s", level, category, msg)
}

func (l *Logger) Info(category, format string, args ...any) {
	l.add("INFO", category, format, args...)
}

func (l *Logger) Warn(category, format string, args ...any) {
	l.add("WARN", category, format, args...)
}

func (l *Logger) Error(category, format string, args ...any) {
	l.add("ERROR", category, format, args...)
}

// List returns a copy of recent log entries (newest first).
func (l *Logger) List() []Entry {
	l.mu.RLock()
	defer l.mu.RUnlock()

	out := make([]Entry, len(l.entries))
	for i := range l.entries {
		out[len(l.entries)-1-i] = l.entries[i]
	}
	return out
}

// Clear removes all stored log entries.
func (l *Logger) Clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = l.entries[:0]
}
