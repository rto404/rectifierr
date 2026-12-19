package app

import "testing"

func resetLogState(t *testing.T) {
	t.Helper()
	logMutex.Lock()
	oldEntries, oldSeq := logEntries, logSeq
	oldStack, oldBlocks := blockStack, taskBlocks
	logEntries, logSeq = nil, 0
	blockStack, taskBlocks = nil, nil
	logMutex.Unlock()
	t.Cleanup(func() {
		logMutex.Lock()
		logEntries, logSeq = oldEntries, oldSeq
		blockStack, taskBlocks = oldStack, oldBlocks
		logMutex.Unlock()
	})
}

func TestIngestTaskBlockFolding(t *testing.T) {
	resetLogState(t)

	if !ingestLocked(LogEntry{Seq: 1, Tag: tagLog, Message: "Processing 3 series..."}) {
		t.Fatal("header should be visible")
	}
	if ingestLocked(LogEntry{Seq: 2, Tag: tagUpdate, Message: "updated"}) {
		t.Fatal("body line should fold into block")
	}
	if ingestLocked(LogEntry{Seq: 3, Tag: tagSkip, Message: "skipped"}) {
		t.Fatal("body line should fold into block")
	}
	if !ingestLocked(LogEntry{Seq: 4, Tag: tagLog, Message: "Finished processing 3 series..."}) {
		t.Fatal("footer should be visible")
	}

	if len(taskBlocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(taskBlocks))
	}
	b := taskBlocks[0]
	if b.Open || b.End == nil || b.End.Seq != 4 {
		t.Fatalf("block not closed correctly: %+v", b)
	}
	if b.Counts[tagUpdate] != 1 || b.Counts[tagSkip] != 1 {
		t.Fatalf("counts = %#v", b.Counts)
	}
	if b.TotalBody != 2 || len(b.Ring) != 2 || b.HiddenCount != 0 {
		t.Fatalf("body accounting: total=%d ring=%d hidden=%d", b.TotalBody, len(b.Ring), b.HiddenCount)
	}
}

func TestIngestTaskBlockRingAndOrphan(t *testing.T) {
	resetLogState(t)

	ingestLocked(LogEntry{Seq: 1, Tag: tagLog, Message: "Quick scan: checking 2 series..."})
	for i := 0; i < maxBlockLines+5; i++ {
		ingestLocked(LogEntry{Seq: int64(i + 2), Tag: tagLog, Message: "body"})
	}
	ingestLocked(LogEntry{Seq: int64(maxBlockLines + 7), Tag: tagLog, Message: "Quick scan: checked 2 files (0 updated, 0 skipped)."})

	if len(taskBlocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(taskBlocks))
	}
	b := taskBlocks[0]
	if len(b.Ring) != maxBlockLines {
		t.Fatalf("ring = %d, want %d", len(b.Ring), maxBlockLines)
	}
	if b.TotalBody != maxBlockLines+5 || b.HiddenCount != 5 {
		t.Fatalf("total=%d hidden=%d, want %d/5", b.TotalBody, b.HiddenCount, maxBlockLines+5)
	}

	resetLogState(t)
	if !ingestLocked(LogEntry{Seq: 1, Tag: tagLog, Message: "Finished processing 5 series..."}) {
		t.Fatal("orphan footer should be visible")
	}
	if len(taskBlocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(taskBlocks))
	}
	orphan := taskBlocks[0]
	if !orphan.Header.Synthetic || orphan.End == nil {
		t.Fatalf("orphan block not synthesized: %+v", orphan)
	}
	if want := "Processing 5 series..."; !contains(orphan.Header.Message, want) {
		t.Fatalf("header message = %q, want substring %q", orphan.Header.Message, want)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
