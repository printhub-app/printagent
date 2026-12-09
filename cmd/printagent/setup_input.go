package main

import (
	"bufio"
	"io"
	"os"
	"sync"
	"time"
)

// lineReader reads the console one line at a time, in a goroutine, so that the wizard can wait for
// Enter while it follows the log. A line asked for and not yet typed stays pending, and goes to the
// next question: nothing typed is lost or read twice.
type lineReader struct {
	in      *bufio.Reader
	once    sync.Once
	req     chan struct{}
	res     chan lineResult
	pending bool
}

type lineResult struct {
	s   string
	err error
}

func newLineReader(r io.Reader) *lineReader {
	return &lineReader{in: bufio.NewReader(r), req: make(chan struct{}), res: make(chan lineResult)}
}

func (r *lineReader) ask() {
	r.once.Do(func() {
		go func() {
			for range r.req {
				s, err := r.in.ReadString('\n')
				r.res <- lineResult{s, err}
			}
		}()
	})
	if !r.pending {
		r.req <- struct{}{}
		r.pending = true
	}
}

// Line waits for the next line, with its end.
func (r *lineReader) Line() (string, error) {
	r.ask()
	res := <-r.res
	r.pending = false
	return res.s, res.err
}

// Enter tells whether a line was typed within d. The input closed counts as no line.
func (r *lineReader) Enter(d time.Duration) bool {
	r.ask()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case res := <-r.res:
		r.pending = false
		return res.err == nil || res.s != ""
	case <-t.C:
		return false
	}
}

// stdin is the console, shared by the wizard and the last "press Enter" of the window.
var stdin = newLineReader(os.Stdin)
