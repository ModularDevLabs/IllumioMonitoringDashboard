package extractor

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAutomationCompletionIsBoundToItsOwnExtraction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		partial bool
	}{
		{"complete", false},
		{"capped", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalState := state
			defer func() { state = originalState }()
			output := filepath.Join(t.TempDir(), "scheduled.csv")
			state = &AppState{
				IsPartial: tc.partial, DatasetCoverage: DatasetCoverage{Partial: tc.partial},
				LastSummary:  []PortProtocolSummary{{FlowCount: 27}},
				LastInsights: AnalyticsInsights{TrafficCategories: []TrafficCategorySummary{{Name: "External/Unmanaged", FlowCount: 12}}},
			}
			// Interleave a new dataset exactly at lock release without relying on
			// scheduling timing. Old code read the global state after this point.
			state.CancelFunc = func() {
				state.Mu.Lock()
				defer state.Mu.Unlock()
				state.FileName = "a different dataset"
				state.IsPartial = !tc.partial
				state.DatasetCoverage = DatasetCoverage{Partial: !tc.partial}
				state.LastSummary = []PortProtocolSummary{{FlowCount: 999}}
				state.LastInsights = AnalyticsInsights{}
			}
			result := markRunFinished(output, false)
			template := ReportTemplate{ID: "tpl"}
			manager := &AutomationManager{storePath: filepath.Join(t.TempDir(), "automation.json"), data: automationStoreData{
				Version: automationStoreVersion, Templates: map[string]ReportTemplate{"tpl": template},
				Runs: []AutomationRun{{ID: "scheduled", TemplateID: "tpl", Status: "running"}},
			}}
			manager.finishExtractedRun(context.Background(), "scheduled", template, result)
			run := manager.data.Runs[0]
			if run.ArtifactPath != output || result.coverage.Partial != tc.partial || state.FileName == output {
				t.Fatalf("automation lost its own dataset: %#v", run)
			}
			if tc.partial {
				if run.Status != "partial" || run.DeliverySkipped == "" || run.Metrics.TotalFlows != 0 {
					t.Fatalf("capped result eligible for success: %#v", run)
				}
			} else if run.Status != "completed" || run.Metrics.TotalFlows != 27 || run.Metrics.ExternalFlows != 12 {
				t.Fatalf("wrong success result or metrics: %#v", run)
			}
		})
	}
}
