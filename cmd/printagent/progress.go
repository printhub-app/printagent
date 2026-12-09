package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/printhub-app/printagent/internal/store"
)

// The service writes where its round stands in progress.json, in its data folder, about once a
// second: the wizard shows it while it follows the first round.

type progressState struct {
	// Phase is "discover" or "read".
	Phase    string    `json:"phase"`
	Pass     int       `json:"pass,omitempty"`
	Done     int       `json:"done"`
	Total    int       `json:"total"`
	Printers int       `json:"printers,omitempty"`
	At       time.Time `json:"at"`
}

type progressFile struct {
	path string
	mu   sync.Mutex
	last time.Time
}

// set writes the state at most once a second, and always at the end of a pass.
func (p *progressFile) set(st progressState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if st.Done < st.Total && now.Sub(p.last) < time.Second {
		return
	}
	p.last, st.At = now, now
	_ = store.SaveJSON(p.path, st)
}

func readProgress(path string) (progressState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return progressState{}, false
	}
	var st progressState
	if json.Unmarshal(data, &st) != nil || st.Total <= 0 {
		return progressState{}, false
	}
	return st, true
}

// progressLine draws the state in one line of the console, under 80 columns.
func progressLine(st progressState) string {
	pct := min(100, max(0, st.Done*100/st.Total))
	const width = 20
	bar := "[" + strings.Repeat("#", pct*width/100) + strings.Repeat(".", width-pct*width/100) + "]"
	switch {
	case st.Phase == "read":
		return fmt.Sprintf("Relevé %s %3d %%  %d/%d imprimante(s)", bar, pct, st.Done, st.Total)
	case st.Pass == 2:
		return fmt.Sprintf("2e essai %s %3d %%  %d/%d adresses muettes, %d imprimante(s)", bar, pct, st.Done, st.Total, st.Printers)
	default:
		return fmt.Sprintf("Recherche %s %3d %%  %d/%d adresses, %d imprimante(s)", bar, pct, st.Done, st.Total, st.Printers)
	}
}
