package illumio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

// Compare to the pre-optimization decoder, including nil slices, row order,
// exact float64-to-int semantics and the position of the first rejected row.
func legacyTrafficRows(body io.Reader, blockedOnly bool) ([]TrafficFlow, error) {
	dec := json.NewDecoder(body)
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	out := make([]TrafficFlow, 0)
	for dec.More() {
		var row map[string]interface{}
		if err := dec.Decode(&row); err != nil {
			return nil, fmt.Errorf("decode PCE query result: %w", err)
		}
		flow, err := parseTrafficFlowRow(row, len(out)+1, blockedOnly)
		if err != nil {
			return nil, err
		}
		out = append(out, flow)
	}
	_, err := dec.Token()
	return out, err
}

const fixtureTime = `"timestamp_range":{"first_detected":"2026-03-01T01:02:03.123456789+01:00","last_detected":"2026-03-03T04:05:06Z"}`
const fixtureFields = `"src":{"ip":"10.0.0.1","workload":{"href":"/workloads/1","labels":[{"key":"env","value":"Prod","href":"ignored"},{"key":"app","value":"API"},{"key":"bu","value":"Payments"},{"key":"role","value":"Database"}]}},"dst":{"ip":"10.0.0.2","fqdn":"db.example","workload":{"href":"/workloads/2","labels":[{"key":"env","value":"Dev"},{"key":"app","value":"API"},{"key":"bu","value":"Payments"},{"key":"role","value":"Database"}]}},"service":{"proto":6,"port":443,"process_name":"app"},"num_connections":7,"policy_decision":" ALLOWED ","draft_policy_decision":"Blocked"`
const fixtureRow = `{` + fixtureFields + `,` + fixtureTime + `}`

func assertTrafficParity(t *testing.T, row []byte) {
	t.Helper()
	for _, blocked := range []bool{true, false} {
		// Put one accepted record first to verify row indexing, buffer reuse,
		// all-or-nothing errors, and that the first row cannot be mutated.
		payload := append([]byte("["+fixtureRow+","), row...)
		payload = append(payload, ']')
		want, werr := legacyTrafficRows(bytes.NewReader(payload), blocked)
		got, gerr := decodeTrafficFlowResponse(newTrafficDownloadTracker(bytes.NewReader(payload), nil), blocked, 2)
		if (werr != nil) != (gerr != nil) || (werr != nil && werr.Error() != gerr.Error()) || !reflect.DeepEqual(want, got) {
			t.Fatalf("blocked=%t row=%q old=%#v %v new=%#v %v", blocked, row, want, werr, got, gerr)
		}
	}
}
func TestWireTrafficMatchesLegacy(t *testing.T) {
	for _, fields := range []string{
		fixtureFields,
		`"src":null,"dst":{"workload":{"labels":[]}},"service":null`,
		`"unknown":[null,{},123],"num_connections":17.998,"service":{"proto":6.1,"port":-1000}`,
		`"src":{"workload":{"labels":[null,{},{"href":"only"},{"key":""},{"value":"only value"},{"key":"only key"}]}}`,
		`"src":{"workload":{"labels":[null,17,{"key":false,"value":"v"}]}},"policy_decision":22,"num_connections":"7"`,
		`"src":{"ip":"first","workload":{"href":"replaced"}},"src":{"ip":"last"}`,
		`"src":{"ip":"not retained","ip":null},"dst":{"IP":"must not match"}`,
		`"d\u0073t":{"ip":"1.2.3.4"},"policy_decision":"\u2603-\/\"B"`,
		`"dst":{"IP":"ignore","fqDn":"ignore"},"SRC":{"ip":"ignore"},"Num_connections":1`,
		`"unknown":[{"i":1e400}]`, `"foo":` + strings.Repeat("9", 400),
		`"unknown":` + strings.Repeat("[", 50) + "null" + strings.Repeat("]", 50),
		`"service":{"proto":6e0,"port":9.301e3},"num_connections":9007199254740993`,
	} {
		assertTrafficParity(t, []byte("{"+fields+","+fixtureTime+"}"))
	}
	for _, row := range []string{`null`, `"not map"`, `[]`, `{}`, `{"timestamp_range":{}}`,
		`{"timestamp_range":{"first_detected":"bad"}}`, `{"timestamp_range":{"first_detected":null,"last_detected":"bad"}}`,
		`{"timestamp_range":{"first_detected":7}}`, `{"timestamp_range":{"first_detected":"2026-01-01T00:00:00Z","last_detected":4}}`,
		`{"timestamp_range":{"first_detected":""}}`, `{"timestamp_range":{"first_detected":"2026-01-01T00:00:00Z","last_detected":""}}`,
	} {
		assertTrafficParity(t, []byte(row))
	}
}

func FuzzWireTrafficMatchesLegacy(f *testing.F) {
	for _, seed := range []string{fixtureRow, `{}`, `[null]`, `{"policy_decision":"yes","policy_decision":null}`, `{"unknown":{"value":1e999}}`} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 8192 || !json.Valid(raw) {
			return
		}
		assertTrafficParity(t, raw)
		for _, field := range []string{"src", "service", "timestamp_range", "unused"} {
			assertTrafficParity(t, []byte("{"+fixtureTime+",\""+field+"\":"+string(raw)+"}"))
		}
	})
}

func TestTrafficCapacityIsOnlyAHint(t *testing.T) {
	if trafficInitialCapacity([]int{1 << 30}) != 8192 || trafficInitialCapacity([]int{-1}) != 0 {
		t.Fatal("unbounded row capacity")
	}
	payload := "[" + strings.Repeat(fixtureRow+",", 8) + fixtureRow + "]"
	got, err := decodeTrafficFlowResponse(newTrafficDownloadTracker(strings.NewReader(payload), nil), false, 1)
	if err != nil || len(got) != 9 {
		t.Fatalf("flow count limited by hint: %d, %v", len(got), err)
	}
}

func BenchmarkTrafficRows(b *testing.B) {
	payload := []byte("[" + strings.Repeat(fixtureRow+",", 4095) + fixtureRow + "]")
	for _, mode := range []string{"legacy", "wire"} {
		b.Run(mode, func(b *testing.B) {
			b.SetBytes(int64(len(payload)))
			b.ReportAllocs()
			for b.Loop() {
				var flows []TrafficFlow
				var err error
				if mode == "wire" {
					flows, err = decodeTrafficFlowResponse(newTrafficDownloadTracker(bytes.NewReader(payload), nil), false, 4096)
				} else {
					flows, err = legacyTrafficRows(bytes.NewReader(payload), false)
				}
				if len(flows) != 4096 || err != nil {
					b.Fatal(len(flows), err)
				}
			}
		})
	}
}
