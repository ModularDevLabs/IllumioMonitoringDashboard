package extractor

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"illumio-dash/internal/extractor/illumio"
)

// Run the same extraction path as the UI and inspect the request received by
// the mock PCE, not just the Go value returned by the filter builder. Nil,
// [], [[]] and [null] have different wire representations.
func TestExtractionEndpointFiltersOnWire(t *testing.T) {
	ref := func(id string) illumio.LabelRef {
		return illumio.LabelRef{Label: &illumio.Href{Href: "/labels/" + id}}
	}
	scanners := illumio.LabelRef{LabelGroup: &illumio.Href{Href: "/label_groups/1"}}
	anyEndpoint := [][]illumio.LabelRef{{}}
	discovery := &DiscoveryData{
		Labels: []illumio.Label{
			{Key: "env", Value: "Prod", Href: "/labels/1"},
			{Key: "app", Value: "Directory", Href: "/labels/2"},
			{Key: "bu", Value: "PCW", Href: "/labels/3"},
			{Key: "bu", Value: "NonPCW", Href: "/labels/4"},
		},
		LabelGroups: []illumio.LabelGroup{{Name: "Scanners", Href: "/label_groups/1"}},
	}
	type filterCase struct {
		name                string
		form                Config
		sources, dests      [][]illumio.LabelRef
		exSrc, exDst        []illumio.LabelRef
		services, exService []interface{}
		rejectedToken       string
	}
	cases := []filterCase{
		{name: "scope-only", sources: anyEndpoint, dests: anyEndpoint},
		{name: "exclusions-only", form: Config{ExcludeSrc: "Scanners, Directory, ", ExcludeDst: "Directory,"},
			sources: anyEndpoint, dests: anyEndpoint, exSrc: []illumio.LabelRef{scanners, ref("2")}, exDst: []illumio.LabelRef{ref("2")}},
		{name: "source-only", form: Config{SrcLabels: "PCW, ", DstLabels: " , "},
			sources: [][]illumio.LabelRef{{ref("3")}}, dests: anyEndpoint},
		{name: "destination-only", form: Config{DstLabels: "NonPCW, "},
			sources: anyEndpoint, dests: [][]illumio.LabelRef{{ref("4")}}},
		{name: "service-only", form: Config{Services: "TCP:443", ExcludeServices: "UDP:53"},
			sources: anyEndpoint, dests: anyEndpoint,
			services:  []interface{}{map[string]interface{}{"port": float64(443), "proto": float64(6)}},
			exService: []interface{}{map[string]interface{}{"port": float64(53), "proto": float64(17)}}},
		{name: "both-with-exclusions", form: Config{SrcLabels: "PCW, NonPCW, Prod,", DstLabels: "NonPCW,", ExcludeSrc: "Scanners", ExcludeDst: "Directory"},
			sources: [][]illumio.LabelRef{{ref("3"), ref("4")}, {ref("1")}}, dests: [][]illumio.LabelRef{{ref("4")}},
			exSrc: []illumio.LabelRef{scanners}, exDst: []illumio.LabelRef{ref("2")}},
		{name: "unknown-source", form: Config{SrcLabels: "SourceTypo"}, rejectedToken: "SourceTypo"},
		{name: "unknown-destination", form: Config{DstLabels: "DestTypo"}, rejectedToken: "DestTypo"},
		{name: "partially-resolved-source", form: Config{SrcLabels: "PCW, SourceTypo"}, rejectedToken: "SourceTypo"},
		{name: "partially-resolved-exclusions", form: Config{ExcludeSrc: "Scanners, ExclusionTypo"}, rejectedToken: "ExclusionTypo"},
		{name: "unknown-destination-exclusion", form: Config{ExcludeDst: "DestExclusionTypo"}, rejectedToken: "DestExclusionTypo"},
		{name: "unknown-service", form: Config{Services: "ServiceTypo"}, rejectedToken: "ServiceTypo"},
		{name: "unknown-service-exclusion", form: Config{ExcludeServices: "TCP:443, ServiceTypo"}, rejectedToken: "ServiceTypo"},
	}
	previousState := state
	t.Cleanup(func() { state = previousState })
	for _, scope := range []string{trafficScopeAll, trafficScopeBlocked} {
		for _, tc := range cases {
			t.Run(scope+"/"+tc.name, func(t *testing.T) {
				pce := newPartialExtractionPCE(t, "open-filter", "")
				profile := PCEProfile{Name: "fixture", PCEURL: pce.server.URL, OrgID: "1", APIKey: "fixture-key", APISecret: "fixture-secret", TrafficScope: trafficScopeBlocked}
				state = &AppState{Profiles: map[string]PCEProfile{"fixture": profile}, DiscoveryCache: discovery,
					DiscoveryKey: discoveryCacheKey(Config{PCEURL: profile.PCEURL, OrgID: profile.OrgID, APIKey: profile.APIKey, APISecret: profile.APISecret})}
				cfg := tc.form
				cfg.ProfileName, cfg.TrafficScope = profile.Name, scope
				cfg.StartDate, cfg.EndDate, cfg.ChunkIntvl = "2026-12-01", "2026-12-01", "24h"
				cfg.SavePath, cfg.FileName = t.TempDir(), "result.csv"
				resolved, ctx, err := beginExtractionWithContext(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				runExtraction(ctx, resolved)

				pce.mu.Lock()
				defer pce.mu.Unlock()
				if tc.rejectedToken != "" {
					if len(pce.postAttempts) != 0 || !strings.Contains(state.RunError, tc.rejectedToken) || state.FileName != "" {
						t.Fatalf("invalid filter must stop before any query with an actionable error: POSTs=%v error=%q output=%q", pce.postAttempts, state.RunError, state.FileName)
					}
					return
				}
				if len(pce.queries) != 1 || state.RunError != "" || state.TotalConnections != 1 {
					t.Fatalf("expected one successful mocked extraction: queries=%d error=%q connections=%d", len(pce.queries), state.RunError, state.TotalConnections)
				}
				got := pce.queries["fixture-1"].request
				wantDecisions := []string{}
				if scope == trafficScopeBlocked {
					wantDecisions = []string{"blocked"}
				}
				for _, field := range []struct {
					name      string
					got, want any
				}{
					{"sources.include", got.Sources.Include, tc.sources}, {"sources.exclude", got.Sources.Exclude, append([]illumio.LabelRef{}, tc.exSrc...)},
					{"destinations.include", got.Destinations.Include, tc.dests}, {"destinations.exclude", got.Destinations.Exclude, append([]illumio.LabelRef{}, tc.exDst...)},
					{"services.include", got.Services.Include, append([]interface{}{}, tc.services...)}, {"services.exclude", got.Services.Exclude, append([]interface{}{}, tc.exService...)},
					{"policy_decisions", got.PolicyDecisions, wantDecisions},
				} {
					if !reflect.DeepEqual(field.got, field.want) {
						t.Errorf("submitted %s = %#v; want %#v", field.name, field.got, field.want)
					}
				}
			})
		}
	}
}
