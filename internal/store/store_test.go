package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/printhub-app/printagent/internal/printer"
)

func readings(prefix string, n int) []printer.Reading {
	out := make([]printer.Reading, n)
	for i := range out {
		out[i] = printer.Reading{Address: prefix + "." + string(rune('1'+i)), Counters: []printer.Counter{}, Supplies: []printer.Supply{}}
	}
	return out
}

func TestArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "readings")
	now := time.Date(2026, 11, 2, 14, 5, 1, 0, time.Local)
	path, err := WriteArchive(dir, now, readings("10.0.0", 2))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "20261102-140501.json" {
		t.Errorf("archive name = %s", filepath.Base(path))
	}
	data, _ := os.ReadFile(path)
	var back []printer.Reading
	if err := json.Unmarshal(data, &back); err != nil || len(back) != 2 || !strings.HasPrefix(string(data), "[\n  {") {
		t.Errorf("the archive should hold the readings as indented JSON, like scan -o: %v %q", err, data[:min(20, len(data))])
	}

	for _, old := range []time.Time{now.AddDate(0, 0, -31), now.AddDate(0, 0, -29)} {
		if _, err := WriteArchive(dir, old, readings("10.0.0", 1)); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("à garder"), 0o600)
	removed, err := PruneArchive(dir, now, 30)
	if err != nil || removed != 1 {
		t.Errorf("only the file older than 30 days should go: removed=%d err=%v", removed, err)
	}
	files, newest, err := ArchiveSummary(dir)
	if err != nil || files != 2 || !newest.Equal(now) {
		t.Errorf("summary: files=%d newest=%v err=%v", files, newest, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Error("files that are not archives must be left alone")
	}
	if n, err := PruneArchive(filepath.Join(dir, "absent"), now, 30); n != 0 || err != nil {
		t.Errorf("a missing archive is not an error: %d %v", n, err)
	}
}

func TestQueueKeepsOrderAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	q, err := OpenQueue(dir, 1000, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	for i, prefix := range []string{"10.0.1", "10.0.2", "10.0.3"} {
		if _, err := q.Add(start.Add(time.Duration(i)*time.Hour), readings(prefix, 2)); err != nil {
			t.Fatal(err)
		}
	}
	// Two rounds in the same nanosecond still get two files, in order.
	q.Add(start.Add(2*time.Hour), readings("10.0.4", 1))
	os.WriteFile(filepath.Join(dir, tempPrefix+"123"), []byte("{"), 0o600)

	q, err = OpenQueue(dir, 1000, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, tempPrefix+"123")); !os.IsNotExist(err) {
		t.Error("a temporary file left by a stop should be removed")
	}
	if n, _ := q.Len(); n != 7 {
		t.Fatalf("the queue should still hold 7 readings after a restart, not %d", n)
	}
	var order []string
	sent, err := q.Drain(context.Background(), func(_ context.Context, rs []printer.Reading) (int, error) {
		order = append(order, rs[0].Address)
		return len(rs), nil
	})
	if err != nil || sent != 7 || strings.Join(order, " ") != "10.0.1.1 10.0.2.1 10.0.3.1 10.0.4.1" {
		t.Errorf("sent=%d order=%v err=%v", sent, order, err)
	}
	if n, _ := q.Len(); n != 0 {
		t.Errorf("files sent should be removed, %d readings left", n)
	}
}

func TestQueueStopsAtTheFirstFailure(t *testing.T) {
	q, _ := OpenQueue(t.TempDir(), 1000, 1<<30)
	start := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	q.Add(start, readings("10.0.1", 5))
	q.Add(start.Add(time.Hour), readings("10.0.2", 2))

	down := errors.New("plateforme injoignable")
	calls := 0
	sent, err := q.Drain(context.Background(), func(_ context.Context, rs []printer.Reading) (int, error) {
		calls++
		return 2, down // the first two readings went through, then the network failed
	})
	if !errors.Is(err, down) || sent != 2 || calls != 1 {
		t.Fatalf("sent=%d calls=%d err=%v", sent, calls, err)
	}
	if n, _ := q.Len(); n != 5 {
		t.Errorf("3 + 2 readings should wait, not %d", n)
	}
	var first []string
	q.Drain(context.Background(), func(_ context.Context, rs []printer.Reading) (int, error) {
		first = append(first, rs[0].Address)
		return len(rs), nil
	})
	if strings.Join(first, " ") != "10.0.1.3 10.0.2.1" {
		t.Errorf("what was left of the first file should go first: %v", first)
	}
}

func TestQueueLimits(t *testing.T) {
	q, _ := OpenQueue(t.TempDir(), 5, 1<<30)
	start := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	total := 0
	for i := range 3 {
		dropped, err := q.Add(start.Add(time.Duration(i)*time.Hour), readings("10.0."+string(rune('1'+i)), 2))
		if err != nil {
			t.Fatal(err)
		}
		total += dropped
	}
	if n, _ := q.Len(); total != 2 || n != 4 {
		t.Errorf("over 5 readings, the oldest file should go: dropped=%d left=%d", total, n)
	}

	q, _ = OpenQueue(t.TempDir(), 1000, 10)
	q.Add(start, readings("10.0.1", 1))
	dropped, _ := q.Add(start.Add(time.Hour), readings("10.0.2", 1))
	if n, _ := q.Len(); dropped != 1 || n != 1 {
		t.Errorf("over the size limit, the newest file alone should stay: dropped=%d left=%d", dropped, n)
	}
}

func TestQueueSetsDamagedFilesAside(t *testing.T) {
	dir := t.TempDir()
	q, _ := OpenQueue(dir, 1000, 1<<30)
	start := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	bad := filepath.Join(dir, fileName(start.UnixNano(), 3))
	os.WriteFile(bad, []byte("pas du JSON"), 0o600)
	q.Add(start.Add(time.Hour), readings("10.0.2", 1))

	sent, err := q.Drain(context.Background(), func(_ context.Context, rs []printer.Reading) (int, error) {
		return len(rs), nil
	})
	if sent != 1 || err == nil || !strings.Contains(err.Error(), "illisible") {
		t.Errorf("the good file should still go and the damaged one be reported: sent=%d err=%v", sent, err)
	}
	if _, err := os.Stat(bad + damagedSuffix); err != nil {
		t.Errorf("the damaged file should be set aside: %v", err)
	}
}

type permanentError struct{}

func (permanentError) Error() string   { return "plateforme : Corps JSON invalide. (HTTP 400)" }
func (permanentError) Permanent() bool { return true }

func TestQueueSetsRefusedFilesAside(t *testing.T) {
	dir := t.TempDir()
	q, _ := OpenQueue(dir, 1000, 1<<30)
	start := time.Date(2026, 11, 2, 14, 0, 0, 0, time.UTC)
	q.Add(start, readings("10.0.1", 3))
	q.Add(start.Add(time.Hour), readings("10.0.2", 2))

	var got []string
	sent, err := q.Drain(context.Background(), func(_ context.Context, rs []printer.Reading) (int, error) {
		if rs[0].Address == "10.0.1.1" {
			return 1, permanentError{} // the first reading went through, then the batch was refused
		}
		got = append(got, rs[0].Address)
		return len(rs), nil
	})
	if sent != 3 || err == nil || !strings.Contains(err.Error(), "refusé") {
		t.Errorf("the next file should still go and the refused one be reported: sent=%d err=%v", sent, err)
	}
	if strings.Join(got, " ") != "10.0.2.1" {
		t.Errorf("files sent after the refusal: %v", got)
	}
	if n, _ := q.Len(); n != 0 {
		t.Errorf("a refused file should leave the queue, %d readings left", n)
	}
	aside, _ := filepath.Glob(filepath.Join(dir, "*-2.json"+refusedSuffix))
	if len(aside) != 1 {
		t.Fatalf("the 2 readings left of the refused file should be set aside: %v", aside)
	}
}
