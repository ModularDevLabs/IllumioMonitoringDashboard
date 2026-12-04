package extractor

import (
	"fmt"
	"time"
)

// The console receives every line. Only the pending browser preview is bounded
// when no browser is polling (e.g. a locked workstation during a multi-day run).
const liveLogBacklog = 800

const activeExtractionAnalysisMessage = "An extraction is running. Wait until it finishes before importing or loading another dataset."

// Both methods require s.Mu. takeLiveLogs detaches the slice before the HTTP
// encoder reads it outside the lock.
func (s *AppState) appendLiveLog(line string) {
	if len(s.Logs) >= liveLogBacklog {
		discard := len(s.Logs) - liveLogBacklog/2
		copy(s.Logs, s.Logs[discard:])
		clear(s.Logs[len(s.Logs)-discard:])
		s.Logs = s.Logs[:len(s.Logs)-discard]
		s.OmittedLogLines += discard
	}
	s.Logs = append(s.Logs, line)
}

func (s *AppState) takeLiveLogs() []string {
	lines := s.Logs
	if s.OmittedLogLines != 0 {
		lines = append([]string{fmt.Sprintf("Live preview omitted %d earlier log lines. Extraction results are unaffected.", s.OmittedLogLines)}, lines...)
	}
	s.Logs = []string{}
	s.OmittedLogLines = 0
	return lines
}

// All fields are protected by state.Mu and copied by value into /api/status.
// Windows count terminal leaves of the split tree, never discarded parents.
type extractionWindowProgress struct {
	CompleteWindows int `json:"completeWindows"`
	CappedWindows   int `json:"cappedWindows"`
	MissingWindows  int `json:"missingWindows"`
	PartialChunks   int `json:"partialChunks"`
	UnqueriedChunks int `json:"unqueriedChunks"`
}

func (p *extractionWindowProgress) retainWindow(capped bool) {
	if capped {
		p.CappedWindows++
	} else {
		p.CompleteWindows++
	}
}

func recordMissingWindowProgress(_ ExtractionWindow) {
	state.Mu.Lock()
	state.WindowProgress.MissingWindows++
	state.LastProgressAt = time.Now().UTC()
	state.Mu.Unlock()
}
