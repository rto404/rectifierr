package main

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
)

//go:embed webui.html
var webuiHTML string

func indexHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, webuiHTML)
}

func logsHandler(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	cat := r.URL.Query().Get("category")
	tag := r.URL.Query().Get("tag")

	logMutex.RLock()
	out := make([]LogEntry, 0, len(logEntries))
	for _, e := range logEntries {
		if e.Seq <= after {
			continue
		}
		if cat != "" && cat != "all" && e.Category != cat {
			continue
		}
		if tag != "" && tag != "all" && e.Tag != tag {
			continue
		}
		out = append(out, e)
	}
	// Block descriptors carry the folded scan bodies (aggregates + display
	// ring); only blocks updated since `after` are sent, so collapsed-away
	// lines are never delivered. Open blocks are always included when fresh
	// enough to keep live tabs streaming.
	blocks := make([]*TaskBlock, 0)
	for _, b := range snapshotBlocksLocked() {
		if b.UpdatedSeq > after {
			blocks = append(blocks, b)
		}
	}
	logMutex.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"entries": out, "blocks": blocks})
}

func jobHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	go runJob()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "started"})
}

func scanFilesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := resolveMkvTools(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	go scanLibraryFiles()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "started"})
}

func scanChangedHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := resolveMkvTools(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	go scanChangedFiles()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "started"})
}

func scanErrorsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	errs, err := errorList()
	if err != nil {
		http.Error(w, "Failed to read scan errors", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(errs)
}
