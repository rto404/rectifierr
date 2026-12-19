package app

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Scan-state database (bbolt): remembers which media files have been
// audio-checked so library re-scans can skip unchanged files with a single
// stat call instead of spawning mkvmerge per file.
//
// Layout:
//   - bucket "seen":   path -> 16-byte fingerprint (size + modTimeUnixNano).
//     Presence means "successfully checked at this fingerprint".
//   - bucket "errors":  path -> timestamped error message of the last failed
//     check. A path is never in both buckets: success deletes the error entry,
//     failure deletes the seen entry (a failed fingerprint must never read as
//     "unchanged").
//   - bucket "meta":    "settingsHash" -> hash of the normalized preferred
//     audio languages. A mismatch means the user's preferences changed, so all
//     fingerprints are treated as unseen once and the hash is re-baselined.
//
// The file lives next to the conf (configDir/scanstate.db, i.e. /data in
// Docker). Every commit is atomic, so there is no save scheduling: records are
// written as scans complete them.

var (
	scanDB       *bolt.DB
	scanDBMu     sync.Mutex // guards scanDBWarned only; bbolt handles its own locking
	scanDBWarned bool
)

var (
	bucketSeen   = []byte("seen")
	bucketErrors = []byte("errors")
	bucketMeta   = []byte("meta")
	metaSettings = []byte("settingsHash")
)

func scanStatePath() string {
	return filepath.Join(configDir, "scanstate.db")
}

// openScanState opens (creating) the state database. A failure is not fatal:
// scans proceed without skipping, exactly like before this feature existed.
func openScanState() error {
	db, err := bolt.Open(scanStatePath(), 0600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return err
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketSeen, bucketErrors, bucketMeta} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return err
	}
	scanDB = db
	return nil
}

func closeScanState() error {
	if scanDB == nil {
		return nil
	}
	return scanDB.Close()
}

// scanStateAvailable reports whether the DB is usable. When it is not, callers
// skip all state checks/records and behave like the pre-state code paths.
func scanStateAvailable() bool {
	return scanDB != nil
}

// warnScanState logs the first state-database failure only, so a broken DB
// degrades to full scans instead of one ERROR line per file.
func warnScanState(format string, args ...any) {
	scanDBMu.Lock()
	warned := scanDBWarned
	scanDBWarned = true
	scanDBMu.Unlock()
	if !warned {
		logf("MKV", tagError, format, args...)
	}
}

// encodeFingerprint packs size + modTimeUnixNano into 16 bytes.
func encodeFingerprint(size, modNano int64) []byte {
	out := make([]byte, 16)
	binary.BigEndian.PutUint64(out[0:8], uint64(size))
	binary.BigEndian.PutUint64(out[8:16], uint64(modNano))
	return out
}

// checkSeen reports whether path was successfully checked at exactly this
// size+mtime. Any DB error reads as "not seen" (safe direction: rescan).
func checkSeen(path string, size, modNano int64) bool {
	if !scanStateAvailable() {
		return false
	}
	want := encodeFingerprint(size, modNano)
	var found bool
	err := scanDB.View(func(tx *bolt.Tx) error {
		got := tx.Bucket(bucketSeen).Get([]byte(path))
		found = len(got) == 16 && string(got) == string(want)
		return nil
	})
	if err != nil {
		warnScanState("Scan state unreadable, checking all files: %v", err)
		return false
	}
	return found
}

// recordSuccess stores path's fingerprint as successfully checked and clears
// any previous error entry, atomically.
func recordSuccess(path string, size, modNano int64) {
	if !scanStateAvailable() {
		return
	}
	err := scanDB.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucketSeen).Put([]byte(path), encodeFingerprint(size, modNano)); err != nil {
			return err
		}
		return tx.Bucket(bucketErrors).Delete([]byte(path))
	})
	if err != nil {
		warnScanState("Could not record scan state for %s: %v", path, err)
	}
}

// recordError drops any seen entry for path (a failed check must never read
// as "unchanged") and stores the failure for the errors list. Callers must
// only invoke this for paths that exist on disk; vanished files are log-only.
func recordError(path, message string) {
	if !scanStateAvailable() {
		return
	}
	val := make([]byte, 8+len(message))
	binary.BigEndian.PutUint64(val[0:8], uint64(time.Now().UnixNano()))
	copy(val[8:], message)
	err := scanDB.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bucketSeen).Delete([]byte(path)); err != nil {
			return err
		}
		return tx.Bucket(bucketErrors).Put([]byte(path), val)
	})
	if err != nil {
		warnScanState("Could not record scan error for %s: %v", path, err)
	}
}

// scanErrorEntry is one row of the errors bucket for API/UI visibility.
type scanErrorEntry struct {
	Path    string `json:"path"`
	Message string `json:"message"`
	Checked string `json:"checkedAt"`
}

// errorList returns all recorded scan failures, oldest first.
func errorList() ([]scanErrorEntry, error) {
	out := []scanErrorEntry{}
	if !scanStateAvailable() {
		return out, nil
	}
	err := scanDB.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketErrors).ForEach(func(k, v []byte) error {
			e := scanErrorEntry{Path: string(k)}
			if len(v) >= 8 {
				e.Checked = time.Unix(0, int64(binary.BigEndian.Uint64(v[0:8]))).Format(time.RFC3339)
				e.Message = string(v[8:])
			} else {
				e.Message = string(v)
			}
			out = append(out, e)
			return nil
		})
	})
	return out, err
}

// pruneScanState deletes seen/errors rows for paths the caller did not visit
// (deleted or renamed files). Only full scans can prune: quick scans cannot
// tell "gone" from "not visited". Returns the number of rows dropped.
func pruneScanState(visited map[string]bool) (int, error) {
	dropped := 0
	if !scanStateAvailable() {
		return 0, nil
	}
	err := scanDB.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketSeen, bucketErrors} {
			var stale [][]byte
			if err := tx.Bucket(b).ForEach(func(k, _ []byte) error {
				if !visited[string(k)] {
					stale = append(stale, append([]byte(nil), k...))
				}
				return nil
			}); err != nil {
				return err
			}
			for _, k := range stale {
				if err := tx.Bucket(b).Delete(k); err != nil {
					return err
				}
				dropped++
			}
		}
		return nil
	})
	return dropped, err
}

// settingsFingerprint hashes the normalized preferred-language list. Any
// change in preferences must re-check every known file, since "already
// correct" was decided under the old list.
func settingsFingerprint() string {
	var tags []string
	for _, p := range strings.Split(config.AudioLanguages, ",") {
		if t := normalizeLang(p); t != "" {
			tags = append(tags, t)
		}
	}
	h := fnv.New64a()
	fmt.Fprint(h, strings.Join(tags, ","))
	return fmt.Sprintf("%x", h.Sum64())
}

// scanEpochChanged reports whether preferences changed since the state was
// last baselined (or the state is fresh/empty). Callers treat every file as
// unseen when true and re-baseline on successful completion.
func scanEpochChanged() bool {
	if !scanStateAvailable() {
		return false
	}
	var stored []byte
	err := scanDB.View(func(tx *bolt.Tx) error {
		stored = append([]byte(nil), tx.Bucket(bucketMeta).Get(metaSettings)...)
		return nil
	})
	if err != nil {
		warnScanState("Scan state unreadable, checking all files: %v", err)
		return true
	}
	return string(stored) != settingsFingerprint()
}

// noteScanEpoch stores the current preferences hash after a completed scan.
func noteScanEpoch() {
	if !scanStateAvailable() {
		return
	}
	if err := scanDB.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketMeta).Put(metaSettings, []byte(settingsFingerprint()))
	}); err != nil {
		warnScanState("Could not store scan settings generation: %v", err)
	}
}

// stateCounts is a tiny debug helper for logs: rows per bucket.
func stateCounts() (seen, errs int) {
	if !scanStateAvailable() {
		return 0, 0
	}
	_ = scanDB.View(func(tx *bolt.Tx) error {
		seen = tx.Bucket(bucketSeen).Stats().KeyN
		errs = tx.Bucket(bucketErrors).Stats().KeyN
		return nil
	})
	return seen, errs
}

// ensureConfigDirForState makes sure the state file's directory exists (it is
// configDir, already created in main, but tests use scratch dirs).
func ensureConfigDirForState() error {
	return os.MkdirAll(configDir, 0755)
}
