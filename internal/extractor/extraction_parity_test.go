package extractor

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"illumio-dash/internal/extractor/illumio"
)

// These fingerprints are from the pre-optimization extractor, not computed from
// the new implementation. Map iteration makes physical CSV row order undefined;
// compare the exact header and sorted rows, retaining every column and duplicate.
func TestPerformanceRCDataParity(t *testing.T) {
	for _, scenario := range []string{"all", "blocked", "capped"} {
		t.Run(scenario, func(t *testing.T) {
			old := state
			defer func() { state = old }()
			scope := trafficScopeAll
			if scenario == "blocked" {
				scope = trafficScopeBlocked
			}
			var mu sync.Mutex
			jobs := map[string]illumio.AsyncQueryRequest{}
			var submitted []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					var q illumio.AsyncQueryRequest
					if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
						t.Error(err)
						w.WriteHeader(400)
						return
					}
					q.QueryName = ""
					payload, err := json.Marshal(q)
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					id := fmt.Sprintf("fixture-%d", len(jobs)+1)
					jobs[id] = q
					submitted = append(submitted, string(payload))
					mu.Unlock()
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]string{"href": "/orgs/1/traffic_flows/async_queries/" + id})
					return
				}
				if r.Method == http.MethodDelete {
					w.WriteHeader(204)
					return
				}
				id := filepath.Base(r.URL.Path)
				download := id == "download"
				if download {
					id = filepath.Base(filepath.Dir(r.URL.Path))
				}
				mu.Lock()
				q, ok := jobs[id]
				mu.Unlock()
				if r.Method != http.MethodGet || !ok {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				start, _ := time.Parse(time.RFC3339, q.StartDate)
				end, _ := time.Parse(time.RFC3339, q.EndDate)
				rows := parityTrafficRows(start, scenario == "blocked")
				if download {
					_ = json.NewEncoder(w).Encode(rows)
					return
				}
				matches := len(rows)
				if start.Day() == 31 && start.Hour() < 12 && (end.Sub(start) > 6*time.Hour || scenario == "capped") {
					matches = 220000
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "completed", "matches_count": matches, "flows_count": len(rows)})
			}))
			defer server.Close()
			cfg := Config{ProfileName: "golden", SavePath: t.TempDir(), FileName: "traffic.csv", StartDate: "2026-01-31", EndDate: "2026-02-01", ChunkIntvl: "12h", AnalysisPrimary: "bu", AnalysisSecondary: "app", TrafficScope: scope}
			// JSON assignment keeps this exact-mode fixture runnable against older RCs
			// whose Config predated the optional capped-window field.
			if scenario == "capped" {
				if err := json.Unmarshal([]byte(`{"keep_capped_rows":true}`), &cfg); err != nil {
					t.Fatal(err)
				}
			}
			profile := PCEProfile{Name: "golden", PCEURL: server.URL, OrgID: "1", APIKey: "fixture", APISecret: "fixture"}
			state = &AppState{Profiles: map[string]PCEProfile{"golden": profile}, DiscoveryCache: &DiscoveryData{Labels: []illumio.Label{{Key: "bu", Value: "Operations"}, {Key: "app", Value: "Example"}, {Key: "env", Value: "Prod"}}}, DiscoveryKey: discoveryCacheKey(Config{PCEURL: profile.PCEURL, OrgID: "1", APIKey: "fixture", APISecret: "fixture"})}
			cfg, ctx, err := beginExtraction(cfg)
			if err != nil {
				t.Fatal(err)
			}
			runExtraction(ctx, cfg)
			if !state.IsDone || state.IsPartial != (scenario == "capped") || state.FileName == "" {
				t.Fatalf("unexpected result: %s, partial=%v", state.RunError, state.IsPartial)
			}
			raw, err := os.ReadFile(state.FileName)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) < 18 || len(state.LastInsights.MonthlyPortProtocol) < 2 {
				t.Fatal("fixture did not exercise ranked talkers and multiple months")
			}
			sort.Slice(rows[1:], func(i, j int) bool { return slices.Compare(rows[i+1], rows[j+1]) < 0 })
			var canonical bytes.Buffer
			if err := csv.NewWriter(&canonical).WriteAll(rows); err != nil {
				t.Fatal(err)
			}
			imported, err := parseCSVAnalyticsInputsDetailed([]csvAnalyticsInput{{Name: "first.csv", Reader: bytes.NewReader(canonical.Bytes())}, {Name: "second.csv", Reader: bytes.NewReader(canonical.Bytes())}}, "bu", "app")
			if err != nil {
				t.Fatal(err)
			}
			if imported.Coverage.DeduplicatedRecords == 0 {
				t.Fatal("fixture did not exercise duplicate CSV rows")
			}
			coverageManifest, err := os.ReadFile(extractionManifestPath(state.FileName))
			if err != nil {
				t.Fatal(err)
			}
			var manifest any
			if err = json.Unmarshal(coverageManifest, &manifest); err != nil {
				t.Fatal(err)
			}
			sort.Strings(submitted)
			fields := []any{submitted, rows, state.LastSummary, state.LastInsights, state.DatasetCoverage, manifest, imported}
			labels := []string{"PCE requests", "CSV header/rows", "service summary", "analytics", "coverage", "coverage manifest", "two-file reimport"}
			got := make([]string, len(fields))
			for i, field := range fields {
				data, err := json.Marshal(field)
				if err != nil {
					t.Fatal(err)
				}
				got[i] = fmt.Sprintf("%x", sha256.Sum256(data))
			}
			want := parityDigests[scenario]
			for i, h := range got {
				if i >= len(want) || h != want[i] {
					t.Errorf("%s: pre-optimization digest mismatch; got %s", labels[i], h)
				}
			}
		})
	}
}

func parityTrafficRows(start time.Time, blocked bool) []map[string]any {
	rows := []map[string]any{}
	for i := 0; i < 24; i++ {
		n := i % 20
		labels := []map[string]string{{"key": "bu", "value": "Operations"}, {"key": "app", "value": fmt.Sprintf("App-%d", n%3)}, {"key": "env", "value": "Prod"}}
		src := map[string]any{"ip": fmt.Sprintf("192.0.2.%d", n+1), "workload": map[string]any{"href": fmt.Sprintf("/workloads/%d", n), "labels": labels}}
		dst := map[string]any{"ip": fmt.Sprintf("198.51.100.%d", n%4+1), "fqdn": fmt.Sprintf("dst-%d.example", n%4)}
		if n%4 != 0 {
			dst["workload"] = map[string]any{"href": "/workloads/dst", "labels": labels}
		}
		first := start.Add(time.Minute * time.Duration(n+1))
		ts := map[string]string{"first_detected": first.Format(time.RFC3339)}
		if i%3 != 0 {
			ts["last_detected"] = first.Add(90 * time.Second).Format(time.RFC3339)
		}
		row := map[string]any{"src": src, "dst": dst, "timestamp_range": ts, "service": map[string]any{"port": 9300 + n%3, "proto": []int{6, 17}[n%2], "process_name": fmt.Sprintf("svc-%d", n%2)}, "num_connections": n%4 + 1, "draft_policy_decision": "blocked"}
		if blocked {
			row["policy_decision"] = "blocked"
		} else if i%7 != 0 {
			row["policy_decision"] = []string{"allowed", "blocked", "potentially_blocked"}[i%3]
		}
		rows = append(rows, row)
	}
	return rows
}

var parityDigests = map[string][]string{
	"all": {
		"73282cfee436afe89aaf5fbd11db676b6c4b2363877315aa94153226ba9067ee", // PCE requests
		"521076e7321542ca2298f846d86327f13c507f204de4f4fa21547d7bd5a7ac74", // CSV header and rows
		"357f5618669b0e8831eb44fa571eefa2ee016967f0fdf506f9040d2f683a82ef", // service summary
		"91eed18e7568fa24423332061850b1bd3563e4b1c204699f6b1010c9f871cbc7", // full analytics
		"4188335e862082e9e930bfbc499531e12e736f464ec07c8459b0de77f848b853", // coverage
		"89d97cd1035d12ef9a4df1e13d19ad762582d19ec9ad0440c00780936c9ef18f", // manifest
		"f02d6691d56febbdde26f8a69a5b0450c32e22b99e3c062fbe1da0018883a0ff", // two-file reimport
	},
	"blocked": {
		"d0733dd46b1f520373a26820ea07afbdb2cacf9f72434aec19a07a7e32969e1d", // PCE requests
		"74930c104941292ab50d6d38b158ee2c1644e2501265ed51bc54e8630aa0ac9f", // CSV header and rows
		"357f5618669b0e8831eb44fa571eefa2ee016967f0fdf506f9040d2f683a82ef", // service summary
		"91eed18e7568fa24423332061850b1bd3563e4b1c204699f6b1010c9f871cbc7", // full analytics
		"2abf2abc37a5e0126e11a8863d88b754b81e93cd30668017ee4ac1f56489fd37", // coverage
		"89d97cd1035d12ef9a4df1e13d19ad762582d19ec9ad0440c00780936c9ef18f", // manifest
		"056606f5d4b5cf0318062337df8ce10e13cfc2ab1529bae41d93f5ed70aa1c42", // two-file reimport
	},
	"capped": {
		"73282cfee436afe89aaf5fbd11db676b6c4b2363877315aa94153226ba9067ee", // PCE requests
		"1845ca25a63a20d7575d1b3d2308786d53e913b304e94287199ed1dfdf6fd2bb", // CSV header and rows
		"357f5618669b0e8831eb44fa571eefa2ee016967f0fdf506f9040d2f683a82ef", // service summary
		"91eed18e7568fa24423332061850b1bd3563e4b1c204699f6b1010c9f871cbc7", // full analytics
		"2f7106d2ded0c0c80cde650b71355d516805c520ac100ca903f5c9cbe3d17b8b", // coverage
		"6224859d5e633ebc2c518466dad754a50276da5a2b5d6c3b1def50b552df9759", // manifest
		"16d2ce9f576f17c59dd77a0e9c5f29c9d8b97fb0f0baa909c21ecff9db61593c", // two-file reimport
	},
}
