package extractor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveLogBacklogIsBoundedWithoutLosingLatestLines(t *testing.T) {
	s := &AppState{}
	for i := 0; i < 3*liveLogBacklog; i++ {
		s.appendLiveLog(fmt.Sprint(i))
		if len(s.Logs) > liveLogBacklog {
			t.Fatal("unbounded browser backlog")
		}
	}
	dropped := s.OmittedLogLines
	lines := s.takeLiveLogs()
	if dropped == 0 || !strings.Contains(lines[0], fmt.Sprintf("omitted %d earlier", dropped)) || len(lines)-1+dropped != 3*liveLogBacklog {
		t.Fatalf("omissions not accounted for: dropped=%d first=%q count=%d", dropped, lines[0], len(lines))
	}
	for i, line := range lines[1:] {
		if line != fmt.Sprint(dropped+i) {
			t.Fatalf("lost/reordered retained line %d: %q", dropped+i, line)
		}
	}
	s.appendLiveLog("next")
	if got := s.takeLiveLogs(); len(got) != 1 || got[0] != "next" || lines[len(lines)-1] != fmt.Sprint(3*liveLogBacklog-1) {
		t.Fatal("status response reused another poll's log buffer")
	}
}

type extractionStartingBody struct {
	io.ReadCloser
	start func()
}

func (b *extractionStartingBody) Read(buf []byte) (int, error) {
	if b.start != nil {
		b.start()
		b.start = nil
	}
	return b.ReadCloser.Read(buf)
}

func TestAnalysisActivationCannotReplaceAnActiveExtraction(t *testing.T) {
	before, manager := state, datasetManager
	t.Cleanup(func() { state, datasetManager = before, manager })
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	state = &AppState{CancelFunc: cancel, RequestedChunks: 9, WindowProgress: extractionWindowProgress{CompleteWindows: 3}}
	datasetManager = &DatasetManager{data: datasetStoreData{Datasets: map[string]SavedDataset{"prior": {ID: "prior", FileName: "prior.csv"}}}}
	analysisJSONRequest(t, handleDatasetLoad, "/api/datasets/load", `{"id":"prior"}`, http.StatusConflict)
	for _, startsDuringImport := range []bool{false, true} {
		request := newCSVImportRequest(t, []struct{ name, data string }{{"file.csv", "Source IP,Destination IP,Port,Protocol,Flows,Src Env,Dst Env,Src App,Dst App\n10.0.0.1,10.0.0.2,443,TCP,1,Prod,Prod,API,ERP\n"}})
		if startsDuringImport {
			state.CancelFunc = nil
			request.Body = &extractionStartingBody{ReadCloser: request.Body, start: func() { state.CancelFunc = cancel }}
		}
		rec := httptest.NewRecorder()
		handleImportCSV(rec, request)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), activeExtractionAnalysisMessage) {
			t.Fatalf("CSV activation during extraction: %d %s", rec.Code, rec.Body)
		}
		if state.IsDone || state.RequestedChunks != 9 || state.WindowProgress.CompleteWindows != 3 {
			t.Fatal("active extraction progress was replaced")
		}
	}
}
