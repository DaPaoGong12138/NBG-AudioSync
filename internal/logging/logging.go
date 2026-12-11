package logging

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Entry struct {
	Time  string `json:"time"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
}

type Logger struct {
	mu    sync.Mutex
	file  *os.File
	ring  []Entry
	debug bool
}

func New(dir, level string) *Logger {
	_ = os.MkdirAll(dir, 0o755)
	f, _ := os.OpenFile(filepath.Join(dir, "app.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	return &Logger{
		file:  f,
		ring:  make([]Entry, 0, 256),
		debug: strings.EqualFold(level, "debug"),
	}
}

func (l *Logger) Debugf(format string, args ...any) {
	if l.debug {
		l.write("debug", fmt.Sprintf(format, args...))
	}
}

func (l *Logger) Infof(format string, args ...any) {
	l.write("info", fmt.Sprintf(format, args...))
}

func (l *Logger) Warnf(format string, args ...any) {
	l.write("warn", fmt.Sprintf(format, args...))
}

func (l *Logger) Errorf(format string, args ...any) {
	l.write("error", fmt.Sprintf(format, args...))
}

func (l *Logger) write(level, msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := Entry{Time: time.Now().Format("2006-01-02 15:04:05"), Level: level, Msg: msg}
	l.ring = append(l.ring, e)
	if len(l.ring) > 200 {
		l.ring = l.ring[len(l.ring)-200:]
	}
	if l.file != nil {
		fmt.Fprintf(l.file, "%s [%s] %s\n", e.Time, e.Level, e.Msg)
	}
}

func (l *Logger) Entries() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Entry, len(l.ring))
	copy(out, l.ring)
	return out
}

func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}
