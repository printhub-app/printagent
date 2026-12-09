package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/printhub-app/printagent/internal/printer"
)

// Queue holds the readings the platform has not received, one file per round, so that nothing is
// lost when the network or the machine goes down. A file is named after the time it was queued and
// the number of readings it holds, so the queue can be counted without being read.
type Queue struct {
	dir         string
	maxReadings int
	maxBytes    int64
	// last is the time of the newest file, to keep names unique and in order.
	last int64
}

var queueName = regexp.MustCompile(`^(\d{20})-(\d+)\.json$`)

type queued struct {
	name     string
	stamp    int64
	readings int
	size     int64
}

// OpenQueue opens the queue in dir, creating it if needed, and removes the temporary files that a
// stop in the middle of a write may have left.
func OpenQueue(dir string, maxReadings int, maxBytes int64) (*Queue, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	q := &Queue{dir: dir, maxReadings: maxReadings, maxBytes: maxBytes}
	files, err := q.list()
	if err != nil {
		return nil, err
	}
	if n := len(files); n > 0 {
		q.last = files[n-1].stamp
	}
	return q, nil
}

// list returns the queued files, oldest first: names are zero-padded, so their order is the time
// order.
func (q *Queue) list() ([]queued, error) {
	entries, err := os.ReadDir(q.dir)
	if err != nil {
		return nil, err
	}
	var out []queued
	for _, e := range entries {
		m := queueName.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		stamp, _ := strconv.ParseInt(m[1], 10, 64)
		n, _ := strconv.Atoi(m[2])
		out = append(out, queued{name: e.Name(), stamp: stamp, readings: n, size: info.Size()})
	}
	return out, nil
}

func fileName(stamp int64, readings int) string {
	return fmt.Sprintf("%020d-%d.json", stamp, readings)
}

// Add queues readings as one file, then drops the oldest files while the queue is over its limits,
// and returns how many readings were dropped.
func (q *Queue) Add(now time.Time, readings []printer.Reading) (int, error) {
	if len(readings) == 0 {
		return 0, nil
	}
	stamp := now.UnixNano()
	if stamp <= q.last {
		stamp = q.last + 1
	}
	data, err := encode(readings, false)
	if err != nil {
		return 0, err
	}
	if err := writeFile(filepath.Join(q.dir, fileName(stamp, len(readings))), data); err != nil {
		return 0, err
	}
	q.last = stamp
	return q.trim()
}

// trim drops the oldest files while the queue holds too many readings or bytes. The newest file
// always stays.
func (q *Queue) trim() (int, error) {
	files, err := q.list()
	if err != nil {
		return 0, err
	}
	total, size := 0, int64(0)
	for _, f := range files {
		total += f.readings
		size += f.size
	}
	dropped := 0
	for len(files) > 1 && (total > q.maxReadings || size > q.maxBytes) {
		f := files[0]
		if err := os.Remove(filepath.Join(q.dir, f.name)); err != nil {
			return dropped, err
		}
		total -= f.readings
		size -= f.size
		dropped += f.readings
		files = files[1:]
	}
	return dropped, nil
}

// Len returns how many readings wait in the queue.
func (q *Queue) Len() (int, error) {
	files, err := q.list()
	total := 0
	for _, f := range files {
		total += f.readings
	}
	return total, err
}

// QueueLen counts the readings waiting in the queue in dir, without opening it: the service may be
// writing to it at the same time.
func QueueLen(dir string) (int, error) {
	n, err := (&Queue{dir: dir}).Len()
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	return n, err
}

// Drain sends the queued files, oldest first, and removes each one the platform took. It stops at
// the first error and keeps, in order, what was not sent. send returns how many readings, from the
// start of the slice, went through.
//
// A file that cannot be read, or that the platform refuses for good (an error with a Permanent
// method that returns true), would block the queue forever: it is set aside, renamed with a suffix,
// to be looked at, and the files after it still go.
func (q *Queue) Drain(ctx context.Context, send func(context.Context, []printer.Reading) (int, error)) (int, error) {
	files, err := q.list()
	if err != nil {
		return 0, err
	}
	sent := 0
	var setAside error
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return sent, err
		}
		path := filepath.Join(q.dir, f.name)
		readings, err := load(path)
		if err != nil {
			os.Rename(path, path+damagedSuffix)
			setAside = errors.Join(setAside, fmt.Errorf("file d'attente : %s illisible, mis de côté (%v)", f.name, err))
			continue
		}
		n, err := send(ctx, readings)
		sent += n
		if err != nil {
			if !isPermanent(err) {
				if n > 0 && n < len(readings) {
					err = errors.Join(err, q.replace(f, readings[n:]))
				}
				return sent, err
			}
			left := f
			if n > 0 && n < len(readings) {
				if left, err = q.rewrite(f, readings[n:]); err != nil {
					return sent, err
				}
			}
			os.Rename(filepath.Join(q.dir, left.name), filepath.Join(q.dir, left.name+refusedSuffix))
			setAside = errors.Join(setAside, fmt.Errorf("file d'attente : %s refusé par la plateforme, mis de côté (%v)", left.name, err))
			continue
		}
		if err := os.Remove(path); err != nil {
			return sent, err
		}
	}
	return sent, setAside
}

// Suffixes of the files set aside, which the queue no longer counts nor sends.
const (
	damagedSuffix = ".illisible"
	refusedSuffix = ".refuse"
)

func isPermanent(err error) bool {
	var p interface{ Permanent() bool }
	return errors.As(err, &p) && p.Permanent()
}

// replace rewrites a file with the readings left, under the same time, so it keeps its place. The
// new file is written before the old one goes: a stop in between sends a few readings twice rather
// than losing them.
func (q *Queue) replace(f queued, left []printer.Reading) error {
	_, err := q.rewrite(f, left)
	return err
}

// rewrite does the work of replace, and returns the new file.
func (q *Queue) rewrite(f queued, left []printer.Reading) (queued, error) {
	data, err := encode(left, false)
	if err != nil {
		return queued{}, err
	}
	nf := queued{name: fileName(f.stamp, len(left)), stamp: f.stamp, readings: len(left), size: int64(len(data))}
	if err := writeFile(filepath.Join(q.dir, nf.name), data); err != nil {
		return queued{}, err
	}
	return nf, os.Remove(filepath.Join(q.dir, f.name))
}

func load(path string) ([]printer.Reading, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var readings []printer.Reading
	if err := json.Unmarshal(data, &readings); err != nil {
		return nil, err
	}
	return readings, nil
}
