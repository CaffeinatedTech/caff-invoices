package web

// Quarantined statement files: the transient-file lifecycle for a refused import
// (F7.9, ADR-011).
//
// A successful import never writes the file anywhere but the multipart spool, which is
// removed when the request ends. A refused import keeps the bytes so the owner can
// inspect or retry the parse, and offers an explicit discard. The startup sweep removes
// anything older than the grace period, so a forgotten quarantine cannot become a
// permanent copy of a personal financial statement on the volume.
//
// The file is stored under a generated key, never the uploaded filename: the uploader
// controls that name, and a name is exactly the wrong thing to build a path from. A
// small sidecar .json holds the original name and the problems, so the screen can show
// "aug-2026.pdf — 41 rows read, movements do not reconcile" without trusting the bytes
// again.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// quarantineMeta is the sidecar written beside a kept file.
type quarantineMeta struct {
	Key          string    `json:"key"`
	OriginalName string    `json:"original_name"`
	CreatedAt    time.Time `json:"created_at"`
	Problems     string    `json:"problems"`
}

// quarantineKeyPattern is what a key may contain: hex only. It is the validation that
// makes "the key came from the form" safe to join to a directory path.
var quarantineKeyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// validQuarantineKey reports whether a submitted key could name a kept file.
func validQuarantineKey(key string) bool { return quarantineKeyPattern.MatchString(key) }

// quarantineDir is where kept files live: inside the data directory, so backups and the
// volume layout stay one tree.
func (s *Server) quarantineDir() (string, error) {
	if s.cfg.DataDir == "" {
		return "", errors.New("web: no data directory configured for statement quarantine")
	}
	return filepath.Join(s.cfg.DataDir, "statements"), nil
}

// writeQuarantineMeta writes the sidecar.
func writeQuarantineMeta(dir string, meta quarantineMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, meta.Key+".json"), raw, 0o600)
}

// listQuarantine returns the kept files, newest first.
//
// It reads the directory rather than the database because a kept file is a filesystem
// fact, and a metadata row for a file that no longer exists would offer a discard that
// removes nothing.
func (s *Server) listQuarantine() []quarantineRow {
	dir, err := s.quarantineDir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil // no directory yet is the normal first-run state
	}

	var out []quarantineRow
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		key := strings.TrimSuffix(e.Name(), ".json")
		if !validQuarantineKey(key) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var meta quarantineMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			continue
		}
		// Only list a sidecar whose file still exists.
		if _, err := os.Stat(filepath.Join(dir, key+".bin")); err != nil {
			continue
		}
		seen[key] = true
		out = append(out, quarantineRow{
			ID:        key,
			FileName:  meta.OriginalName,
			CreatedAt: meta.CreatedAt.In(time.Local).Format("2 Jan 2006 15:04"),
			Problems:  meta.Problems,
		})
	}
	// A file with no sidecar is still discardable; list it with a placeholder name.
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".bin") {
			continue
		}
		key := strings.TrimSuffix(name, ".bin")
		if !validQuarantineKey(key) || seen[key] {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, quarantineRow{
			ID:        key,
			FileName:  "(name not recorded)",
			CreatedAt: info.ModTime().In(time.Local).Format("2 Jan 2006 15:04"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// discardQuarantine removes a kept file and its sidecar.
func discardQuarantine(dir, key string) error {
	if !validQuarantineKey(key) {
		return errors.New("web: refusing to remove a path that is not a quarantine key")
	}
	var firstErr error
	for _, ext := range []string{".bin", ".json"} {
		path := filepath.Join(dir, key+ext)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// SweepQuarantine removes kept files older than the grace period. It is called at
// startup so a forgotten quarantine does not outlive the failure that created it.
func SweepQuarantine(dir string, olderThan time.Duration, now time.Time) (removed []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < olderThan {
			continue
		}
		name := e.Name()
		var key string
		switch {
		case strings.HasSuffix(name, ".bin"):
			key = strings.TrimSuffix(name, ".bin")
		case strings.HasSuffix(name, ".json"):
			key = strings.TrimSuffix(name, ".json")
		default:
			continue
		}
		if !validQuarantineKey(key) {
			continue
		}
		if err := discardQuarantine(dir, key); err != nil {
			continue // one stuck file must not stop the sweep
		}
		removed = append(removed, name)
	}
	return removed, nil
}
