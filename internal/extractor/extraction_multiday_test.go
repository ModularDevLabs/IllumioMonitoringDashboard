package extractor

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMultiDayExtractionLifetime(t *testing.T) {
	for _, caller := range []string{"manual", "with parent deadline"} {
		t.Run(caller, func(t *testing.T) {
			old := state
			profile := PCEProfile{Name: "fixture", PCEURL: "https://pce.example", OrgID: "1", APIKey: "fixture-key", APISecret: "fixture-secret", KeepCappedRows: true}
			state = &AppState{Profiles: map[string]PCEProfile{profile.Name: profile}}
			defer func() { state = old }()
			cfg := Config{ProfileName: profile.Name, Days: 33, ChunkIntvl: "5m", SavePath: t.TempDir(), FileName: "traffic.csv"}
			var run context.Context
			var resolved Config
			var err error
			var stop func()
			if caller == "manual" {
				resolved, run, err = beginExtraction(cfg)
			} else {
				deadline := time.Now().Add(5 * 24 * time.Hour)
				parent, cancel := context.WithDeadline(context.Background(), deadline)
				defer cancel()
				stop = cancel
				resolved, run, err = beginExtractionWithContext(parent, cfg)
				if err == nil {
					if got, ok := run.Deadline(); !ok || !got.Equal(deadline) {
						t.Fatalf("caller supplied five-day deadline; got %v, %v", got, ok)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if caller == "manual" {
				if d, ok := run.Deadline(); ok {
					t.Fatalf("unexpected whole-run deadline: %v", d)
				}
				stop = state.CancelFunc
			}
			if state.RequestedChunks != 9504 {
				t.Fatalf("requested %d chunks", state.RequestedChunks)
			}
			if resolved.KeepCappedRows {
				t.Fatal("best effort should require per-run opt-in")
			}
			stop()
			select {
			case <-run.Done():
				if run.Err() != context.Canceled {
					t.Fatal(run.Err())
				}
			default:
				t.Fatal("run did not receive cancellation")
			}
		})
	}
	for _, optIn := range []bool{false, true} {
		if (PCEProfile{KeepCappedRows: optIn}).public().KeepCappedRows != optIn ||
			templateToConfig(ReportTemplate{KeepCappedRows: optIn}, "test", time.Now()).KeepCappedRows != optIn {
			t.Fatalf("profile/template did not round-trip opt-in=%v", optIn)
		}
	}
}

func assertCappedOnlyExtraction(t *testing.T, status map[string]any, fixture *partialExtractionPCE, outputDir string) {
	t.Helper()
	file, _ := status["fileName"].(string)
	if status["done"] != true || status["partial"] != true || status["completedChunks"] != float64(0) ||
		filepath.Dir(file) != outputDir || !strings.HasSuffix(file, "_PARTIAL.csv") {
		t.Fatalf("capped windows treated as complete or not saved: %#v", status)
	}
	manifestData, err := os.ReadFile(extractionManifestPath(file))
	if err != nil {
		t.Fatal(err)
	}
	var manifest extractionManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	if !manifest.Partial || len(manifest.CappedWindows) != 2 || len(manifest.MissingWindows) != 0 || len(manifest.CompletedWindows) != 0 || manifest.CompletedChunks != 0 || manifest.Warning == "" {
		t.Fatalf("bad capped coverage: %#v", manifest)
	}
	first, second := manifest.CappedWindows[0], manifest.CappedWindows[1]
	if !first.Start.Equal(manifest.RequestedStart) || !first.EndExclusive.Equal(second.Start) || !second.EndExclusive.Equal(manifest.RequestedEnd) {
		t.Fatalf("overlap or missing coverage: %#v", manifest)
	}
	for _, window := range manifest.CappedWindows {
		if window.RetainedRows != 1 || window.Matches != 220000 || window.Available != 1 || window.Reason == "" {
			t.Fatalf("bad cap metadata: %#v", window)
		}
	}
	fixture.mu.Lock()
	jobs := fixture.nextQuery
	fixture.mu.Unlock()
	if jobs != 3 {
		t.Fatalf("want one parent and two children, got %d jobs", jobs)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 3 || records[0][len(records[0])-1] != "Extraction Status" {
		t.Fatalf("bad records: %#v", records)
	}
	for _, row := range records[1:] {
		if row[len(row)-1] != "partial" || row[len(row)-2] != "1" {
			t.Fatalf("unexpected capped row: %#v", row)
		}
	}
	if !state.DatasetCoverage.Partial || len(state.DatasetCoverage.CappedWindows) != 2 {
		t.Fatalf("lost capped coverage in analytics: %#v", state.DatasetCoverage)
	}
}
