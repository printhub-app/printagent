// Package logfile is the log of the service: a file that rotates by size, since nobody watches the
// console of a service.
package logfile

import (
	"fmt"
	"os"
	"runtime"
	"sync"
)

// Windows PowerShell 5.1 reads a file without a byte order mark in the ANSI code page, which turns
// "démarré" into "dÃ©marrÃ©" (seen on a customer machine with Get-Content). So on Windows a new log file starts
// with the UTF-8 mark.
var writeBOM = runtime.GOOS == "windows"

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type Writer struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	f    *os.File
	size int64
	// closed is set by Close. Without it, a nil f means that a rotation could not open the new
	// file: the next Write tries again, so that the log comes back once the disk does.
	closed bool
}

// Open appends to the file at path. Past max bytes, the file becomes path.1, the previous path.1
// becomes path.2, and so on up to keep old files.
func Open(path string, max int64, keep int) (*Writer, error) {
	w := &Writer{path: path, max: max, keep: keep}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Writer) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	size := info.Size()
	if size == 0 && writeBOM {
		n, err := f.Write(utf8BOM)
		if err != nil {
			f.Close()
			return err
		}
		size = int64(n)
	}
	w.f, w.size = f, size
	return nil
}

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.f == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

// rotate shifts the old files and starts a new one. When the current file cannot be renamed (on
// Windows, someone may hold it open), the log goes on in it and rotation waits for another max
// bytes.
func (w *Writer) rotate() error {
	w.f.Close()
	w.f = nil
	old := func(i int) string { return fmt.Sprintf("%s.%d", w.path, i) }
	os.Remove(old(w.keep))
	for i := w.keep - 1; i >= 1; i-- {
		os.Rename(old(i), old(i+1))
	}
	renamed := os.Rename(w.path, old(1)) == nil
	if err := w.open(); err != nil {
		return err
	}
	if !renamed {
		w.size = 0
	}
	return nil
}

func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
