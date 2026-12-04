package extractor

import (
	"fmt"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"
)

// Reference implementations pin the pre-optimization semantics. In particular,
// metadata and presentation order belong to the first occurrence of an identity.
func referenceAnalyticsMerge(rows []AnalyticsRecord) []AnalyticsRecord {
	m := make(map[string]AnalyticsRecord, len(rows))
	order := make([]string, 0, len(rows))
	for i, row := range rows {
		key := row.Identity
		if key == "" {
			key = fmt.Sprintf("record-%d", i)
		}
		item, ok := m[key]
		if !ok {
			m[key] = row
			order = append(order, key)
			continue
		}
		item.FlowCount += row.FlowCount
		if item.FirstSeen.IsZero() || (!row.FirstSeen.IsZero() && row.FirstSeen.Before(item.FirstSeen)) {
			item.FirstSeen = row.FirstSeen
		}
		if row.LastSeen.After(item.LastSeen) {
			item.LastSeen = row.LastSeen
		}
		m[key] = item
	}
	out := make([]AnalyticsRecord, 0, len(order))
	for _, key := range order {
		out = append(out, m[key])
	}
	return out
}

func referenceTalkerRanking(items map[string]TalkerSummary, k int) []TalkerSummary {
	rows := make([]TalkerSummary, 0, len(items))
	for _, item := range items {
		rows = append(rows, item)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].FlowCount != rows[j].FlowCount {
			return rows[i].FlowCount > rows[j].FlowCount
		}
		return rows[i].Name < rows[j].Name
	})
	return rows[:min(len(rows), k)]
}

func analyticsBenchmarkRows(n, distinct int) []AnalyticsRecord {
	rows := make([]AnalyticsRecord, n)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := range rows {
		first := start.Add(time.Duration(i%100-25) * 24 * time.Hour)
		rows[i] = AnalyticsRecord{
			Identity: "src|dst|TCP:443|" + strconv.Itoa(i%distinct), SrcEnv: "prod", DstEnv: "dev", SrcApp: "Mail", DstApp: "Directory",
			SrcIP: "192.0.2.1", DstIP: "198.51.100.20", DstFQDN: "service.example", SrcManaged: true, DstManaged: i%2 == 0,
			Protocol: "TCP", ProtocolNumber: 6, Port: 443, Month: first.Format("2006-01"), FlowCount: i % 21,
			FirstSeen: first, LastSeen: first.Add(37 * time.Hour), PolicyDecision: []string{"allowed", "blocked"}[i%2],
			DraftDecision: "potentially_blocked", TrafficScope: "all", Partial: i%5 == 0,
		}
	}
	return rows
}

func TestAnalyticsMergeMatchesPreviousResults(t *testing.T) {
	rows := analyticsBenchmarkRows(2317, 71)
	rand.New(rand.NewSource(90)).Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	for i := range rows {
		// Missing IDs use position-based fallback, as before. Include genuine
		// IDs that collide with those fallback strings in either direction.
		switch i % 11 {
		case 2:
			rows[i].Identity = ""
		case 1:
			rows[i].Identity = "record-" + strconv.Itoa(i+1)
		case 4:
			rows[i].Identity = "record-" + strconv.Itoa(i-2)
		}
		if i%7 == 0 {
			rows[i].FirstSeen = time.Time{}
		}
		if i%13 == 0 {
			rows[i].LastSeen = time.Time{}
		}
	}
	for _, input := range [][]AnalyticsRecord{nil, {}, rows[:1], rows} {
		before := slices.Clone(input)
		got, want := mergeImportedAnalyticsRecords(input), referenceAnalyticsMerge(input)
		if got == nil || !slices.Equal(got, want) {
			t.Fatal("record merge changed a field, order, or cardinality")
		}
		if !slices.Equal(before, input) {
			t.Fatal("merge mutated input rows used for monthly analytics")
		}
	}
}

func analyticsBenchmarkTalkers(n int) map[string]TalkerSummary {
	items := make(map[string]TalkerSummary, n)
	for i := 0; i < n; i++ {
		key := "endpoint-" + strconv.Itoa(i)
		items[key] = TalkerSummary{Name: key, FlowCount: (i * 1597) % 127, UniqueConnections: 1 + i%11}
	}
	return items
}

func TestBoundedTalkerRankingMatchesFullSort(t *testing.T) {
	for _, items := range []map[string]TalkerSummary{nil, analyticsBenchmarkTalkers(5), analyticsBenchmarkTalkers(4096)} {
		for _, k := range []int{0, 1, 12, 15, 30, len(items), len(items) + 1} {
			got := topTalkersFromMap(items, k)
			if got == nil || !slices.Equal(got, referenceTalkerRanking(items, k)) {
				t.Fatalf("exact top %d changed for %d candidates", k, len(items))
			}
			if cap(got) > k {
				t.Fatalf("top %d retained backing storage for %d", k, cap(got))
			}
		}
	}
}

var benchMergedRows []AnalyticsRecord
var benchRankedTalkers []TalkerSummary

func BenchmarkExactAnalyticsMerge(b *testing.B) {
	rows := analyticsBenchmarkRows(100000, 80000)
	for _, impl := range []struct {
		name  string
		merge func([]AnalyticsRecord) []AnalyticsRecord
	}{{"previous", referenceAnalyticsMerge}, {"indexed", mergeImportedAnalyticsRecords}} {
		b.Run(impl.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchMergedRows = impl.merge(rows)
			}
		})
	}
}

func BenchmarkExactTalkerRanking(b *testing.B) {
	items := analyticsBenchmarkTalkers(100000)
	for _, impl := range []struct {
		name string
		rank func(map[string]TalkerSummary, int) []TalkerSummary
	}{{"previous", referenceTalkerRanking}, {"bounded", topTalkersFromMap}} {
		b.Run(impl.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				benchRankedTalkers = impl.rank(items, 12)
			}
		})
	}
}
