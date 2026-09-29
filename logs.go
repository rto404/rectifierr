package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type LogEntry struct {
	Seq      int64  `json:"seq"`
	Time     string `json:"time"`
	Category string `json:"category"`
	Tag      string `json:"tag"`
	Message  string `json:"message"`
}

const maxLogEntries = 2000

// Secondary tags used across all categories. Kept as plain strings so callers
// pass them literally and the UI can filter on them.
const (
	tagLog     = "LOG"
	tagSkip    = "SKIP"
	tagIgnored = "IGNORED"
	tagUpdate  = "UPDATE"
	tagWarning = "WARNING"
	tagError   = "ERROR"
	tagWebhook = "WEBHOOK"
)

var (
	logMutex   sync.RWMutex
	logEntries []LogEntry
	logSeq     int64
	logFile    *os.File
	logPath    string
	logFileMu  sync.Mutex
	logBytes   int64
)

// logMaxBytes caps the on-disk log before it is rotated to <logPath>.1
// (previous backup overwritten). Set from the maxLogFileMb setting; defaults to
// 5 MB. Guarded by logFileMu.
var logMaxBytes int64 = defaultLogMaxBytes

const defaultLogMaxBytes = 5 << 20 // 5 MB

// The category and tag columns are rendered in brackets of equal fixed width
// (colWidth), left-aligned, so every message starts at the same column.
const colWidth = 7

// logf writes one line to stdout, the on-disk log file and the in-memory ring
// buffer. category is the major bucket (SERIES/MKV/WEBHOOK/SYSTEM); tag is the
// secondary tag (LOG/SKIP/UPDATE/WARNING/ERROR/WEBHOOK) used for filtering.
func logf(category, tag, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("%s [%-7s] [%-7s] %s",
		time.Now().Format("2006-01-02 15:04:05"),
		category,
		tag,
		msg)
	fmt.Println(line)

	logMutex.Lock()
	logSeq++
	logEntries = append(logEntries, LogEntry{
		Seq:      logSeq,
		Time:     time.Now().Format(time.RFC3339),
		Category: category,
		Tag:      tag,
		Message:  line,
	})
	if len(logEntries) > maxLogEntries {
		logEntries = logEntries[len(logEntries)-maxLogEntries:]
	}
	logMutex.Unlock()

	writeLine(line, "")
}

// writeLine appends a line to the on-disk log file, rotating when the running
// file exceeds logMaxBytes. stdout is handled by logf.
func writeLine(display, fileSuffix string) {
	line := display + fileSuffix
	logFileMu.Lock()
	defer logFileMu.Unlock()
	if logFile != nil {
		logBytes += int64(len(line) + 1)
		if logBytes > logMaxBytes {
			rotateLocked()
		}
		fmt.Fprintln(logFile, line)
	}
}

// rotateLocked rotates the on-disk log: <logPath> becomes <logPath>.1 (previous
// backup overwritten) and a fresh file is started. Caller holds logFileMu.
func rotateLocked() {
	if logFile == nil || logPath == "" {
		return
	}
	logFile.Close()
	_ = os.Rename(logPath, logPath+".1")
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		logFile = nil
		return
	}
	logFile = f
	logBytes = 0
}

func initLogFile(path string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		logf("SYSTEM", tagError, "Could not open log file %s: %v", path, err)
		return
	}
	logPath = path
	logFile = f
	if st, err := f.Stat(); err == nil {
		logBytes = st.Size()
	}
	if logBytes > logMaxBytes {
		logFileMu.Lock()
		rotateLocked()
		logFileMu.Unlock()
	}
}

// logLineRe matches a persisted log line: "<date> <time> [category] [tag] message".
var logLineRe = regexp.MustCompile(`^(\S+) (\S+) \[(.+?)\] \[(.+?)\] (.*)$`)

// loadLogHistory back-fills the in-memory ring buffer from the on-disk log file
// so the UI shows previous runs' log lines after a restart (kept within
// maxLogEntries). Lines that don't match the current format are skipped.
func loadLogHistory(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}

	logMutex.Lock()
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		m := logLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		cat := strings.TrimSpace(m[3])
		tag := strings.TrimSpace(m[4])
		if cat == "" {
			cat = "SYSTEM"
		}
		if tag == "" {
			tag = tagLog
		}
		logSeq++
		logEntries = append(logEntries, LogEntry{
			Seq:      logSeq,
			Time:     m[1] + " " + m[2],
			Category: cat,
			Tag:      tag,
			Message:  line,
		})
	}
	if len(logEntries) > maxLogEntries {
		logEntries = logEntries[len(logEntries)-maxLogEntries:]
	}
	count := logSeq
	logMutex.Unlock()

	if count > 0 {
		logf("SYSTEM", tagLog, "Loaded %d previous log lines from %s.", count, path)
	}
}
