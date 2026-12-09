// Package store keeps readings on disk: the archive of every round, kept for a number of days, and
// the queue of readings the platform has not received yet.
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/printer"
)

const archiveLayout = "20060102-150405"

// WriteArchive saves the readings of one round as <dir>/YYYYMMDD-HHMMSS.json, in local time, in
// the same JSON as "printagent scan -o".
func WriteArchive(dir string, at time.Time, readings []printer.Reading) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	data, err := encode(readings, true)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, at.Local().Format(archiveLayout)+".json")
	return path, writeFile(path, data)
}

// PruneArchive removes the archive files older than days, judged by the date in their name. Other
// files are left alone.
func PruneArchive(dir string, now time.Time, days int) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	limit := now.AddDate(0, 0, -days)
	removed := 0
	for _, e := range entries {
		at, ok := archiveTime(e)
		if !ok || !at.Before(limit) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// ArchiveSummary counts the archive files and returns the date of the newest one.
func ArchiveSummary(dir string) (files int, newest time.Time, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, time.Time{}, nil
	}
	for _, e := range entries {
		if at, ok := archiveTime(e); ok {
			files++
			if at.After(newest) {
				newest = at
			}
		}
	}
	return files, newest, err
}

func archiveTime(e fs.DirEntry) (time.Time, bool) {
	name, found := strings.CutSuffix(e.Name(), ".json")
	if e.IsDir() || !found {
		return time.Time{}, false
	}
	at, err := time.ParseInLocation(archiveLayout, name, time.Local)
	return at, err == nil
}

func encode(v any, pretty bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if pretty {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeFile writes under a temporary name, then renames, so that nobody ever reads a file half
// written, even when the machine stops in the middle.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), tempPrefix+"*")
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir makes a rename survive a power cut, where the file system needs it. It is best effort:
// Windows cannot sync a folder, and its renames do not need it.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

const tempPrefix = ".tmp-"

// SaveJSON writes v as JSON at path, under a temporary name first.
func SaveJSON(path string, v any) error {
	data, err := encode(v, true)
	if err != nil {
		return err
	}
	return writeFile(path, data)
}
