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
	Seq       int64  `json:"seq"`
	Time      string `json:"time"`
	Category  string `json:"category"`
	Tag       string `json:"tag"`
	Message   string `json:"message"`
	Synthetic bool   `json:"synthetic,omitempty"`
}

const maxLogEntries = 2000

// maxBlockLines caps how many of a task block's body lines are retained for
// display. Body lines beyond this window are folded into the block's counts
// only: they never enter the flat logEntries buffer, so a huge scan can't
// evict earlier rows and they are never sent to the UI.
const maxBlockLines = 200

// TaskBlock is the server-side fold descriptor for one collapsible task
// (series scan / full library scan / quick scan). The UI renders the header,
// the ring (last maxBlockLines body lines) and the footer, and takes the
// summary counts and elapsed-time bounds from the aggregates — the dropped
// interior lines are never needed client-side.
type TaskBlock struct {
	ID          string         `json:"id"`
	Header      LogEntry       `json:"header"`
	End         *LogEntry      `json:"end,omitempty"`
	Open        bool           `json:"open"`
	Counts      map[string]int `json:"counts"`
	TotalBody   int            `json:"totalBody"`
	HiddenCount int            `json:"hiddenCount"`
	FirstTime   string         `json:"firstTime"`
	LastTime    string         `json:"lastTime"`
	Ring        []LogEntry     `json:"ring"`
	UpdatedSeq  int64          `json:"updatedSeq"`
}

// Block boundary patterns. These are the single source of truth for task
// folding (the UI consumes TaskBlock descriptors and does no pattern
// matching itself); keep them in sync with the log lines emitted by
// series.go (Processing/Finished processing N series...) and mkv.go
// (Full library scan / Quick scan start/end lines).
var (
	blockStartRe   = regexp.MustCompile(`(Processing \d+ series\.\.\.|Full library scan: checking .*?\.\.\.|Quick scan: checking .*?\.\.\.)$`)
	blockEndRe     = regexp.MustCompile(`(Finished processing \d+ series\.\.\.|Full library scan: queued \d+ files\.|Quick scan: checked \d+ files \(.*\)\.)$`)
	finishedSeries = regexp.MustCompile(`Finished processing (\d+) series`)
	maxTaskBlocks  = 100
)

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
	// blockStack tracks currently open task blocks (innermost last). Body
	// lines are attributed to the top of the stack, mirroring the UI's old
	// client-side grouping. taskBlocks retains closed blocks while their
	// span is inside the visible buffer window so collapse tabs survive.
	blockStack []*TaskBlock
	taskBlocks []*TaskBlock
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
// Lines inside an open task block are folded into that block's aggregates
// (counts, time bounds, last-maxBlockLines ring) instead of the flat buffer,
// so collapsed-away lines can neither evict earlier rows nor be delivered to
// the UI. Every line still gets a sequence number and is persisted on disk.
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
	e := LogEntry{
		Seq:      logSeq,
		Time:     time.Now().Format(time.RFC3339),
		Category: category,
		Tag:      tag,
		Message:  line,
	}
	if ingestLocked(e) {
		logEntries = append(logEntries, e)
		if len(logEntries) > maxLogEntries {
			logEntries = logEntries[len(logEntries)-maxLogEntries:]
		}
		pruneBlocksLocked()
	}
	logMutex.Unlock()

	writeLine(line, "")
}

// ingestLocked folds e into the block state machine. It reports whether e is
// a visible timeline entry (root line, block header/footer) that belongs in
// the flat buffer; body lines return false. Caller holds logMutex.
func ingestLocked(e LogEntry) bool {
	if blockStartRe.MatchString(e.Message) {
		b := &TaskBlock{
			ID:         fmt.Sprintf("b%d", e.Seq),
			Header:     e,
			Open:       true,
			Counts:     map[string]int{},
			FirstTime:  e.Time,
			LastTime:   e.Time,
			UpdatedSeq: e.Seq,
		}
		blockStack = append(blockStack, b)
		taskBlocks = append(taskBlocks, b)
		return true
	}
	if blockEndRe.MatchString(e.Message) {
		if len(blockStack) > 0 {
			b := blockStack[len(blockStack)-1]
			blockStack = blockStack[:len(blockStack)-1]
			ec := e
			b.End = &ec
			b.Open = false
			b.LastTime = e.Time
			b.UpdatedSeq = e.Seq
		} else {
			// Orphan END: its START is gone (log rotated before this client
			// lifetime). Synthesize a header from the END line so the tab
			// can still be labeled, mirroring the old client behavior.
			hdr := e
			if m := finishedSeries.FindStringSubmatch(e.Message); m != nil {
				hdr.Message = e.Message[:len(e.Message)-len(m[0])] +
					"Processing " + m[1] + " series..."
			}
			hdr.Synthetic = true
			b := &TaskBlock{
				ID:         fmt.Sprintf("b%d", hdr.Seq),
				Header:     hdr,
				Open:       false,
				Counts:     map[string]int{},
				FirstTime:  e.Time,
				LastTime:   e.Time,
				UpdatedSeq: e.Seq,
			}
			ec := e
			b.End = &ec
			taskBlocks = append(taskBlocks, b)
		}
		return true
	}
	if len(blockStack) > 0 {
		b := blockStack[len(blockStack)-1]
		b.Counts[e.Tag]++
		b.TotalBody++
		b.LastTime = e.Time
		b.Ring = append(b.Ring, e)
		if len(b.Ring) > maxBlockLines {
			b.Ring = b.Ring[len(b.Ring)-maxBlockLines:]
		}
		b.HiddenCount = b.TotalBody - len(b.Ring)
		b.UpdatedSeq = e.Seq
		return false
	}
	return true
}

// pruneBlocksLocked drops closed blocks whose whole span has scrolled out of
// the visible buffer, and hard-caps retained blocks. Caller holds logMutex.
func pruneBlocksLocked() {
	if len(logEntries) > 0 {
		first := logEntries[0].Seq
		kept := taskBlocks[:0]
		for _, b := range taskBlocks {
			if !b.Open && b.End != nil && b.End.Seq < first {
				continue
			}
			kept = append(kept, b)
		}
		taskBlocks = kept
	}
	for len(taskBlocks) > maxTaskBlocks {
		// Evict the oldest closed block first; never drop an open one here.
		idx := -1
		for i, b := range taskBlocks {
			if !b.Open {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		taskBlocks = append(taskBlocks[:idx], taskBlocks[idx+1:]...)
	}
}

// snapshotBlocksLocked deep-copies the retained blocks for delivery outside
// the lock. Caller holds logMutex (read or write).
func snapshotBlocksLocked() []*TaskBlock {
	out := make([]*TaskBlock, 0, len(taskBlocks))
	for _, b := range taskBlocks {
		c := *b
		c.Counts = make(map[string]int, len(b.Counts))
		for k, v := range b.Counts {
			c.Counts[k] = v
		}
		c.Ring = append([]LogEntry(nil), b.Ring...)
		if b.End != nil {
			ec := *b.End
			c.End = &ec
		}
		out = append(out, &c)
	}
	return out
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
// so the UI shows previous runs' log lines after a restart. The full file is
// replayed through the block state machine, so old scans get the same
// compaction as live ones: interior body lines fold into per-block aggregates
// (counts, time bounds, display ring) and only visible timeline entries count
// toward maxLogEntries. Lines that don't match the current format are skipped.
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
		e := LogEntry{
			Seq:      logSeq,
			Time:     m[1] + " " + m[2],
			Category: cat,
			Tag:      tag,
			Message:  line,
		}
		if ingestLocked(e) {
			logEntries = append(logEntries, e)
		}
	}
	if len(logEntries) > maxLogEntries {
		logEntries = logEntries[len(logEntries)-maxLogEntries:]
	}
	// No scan runs at startup, so any block still open after replay is dead
	// history: close it so later live lines aren't swallowed into it. The tab
	// still renders (header + ring, no footer) and collapses as history.
	for _, b := range blockStack {
		b.Open = false
	}
	blockStack = nil
	pruneBlocksLocked()
	count := logSeq
	logMutex.Unlock()

	if count > 0 {
		logf("SYSTEM", tagLog, "Loaded %d previous log lines from %s.", count, path)
	}
}
