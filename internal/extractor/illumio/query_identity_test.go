package illumio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTrafficJobReferenceValidation(t *testing.T) {
	client := NewClient("https://example.test", "3", "", "")
	path := "/orgs/3/traffic_flows/async_queries/q-1"
	abs := "https://example.test/api/v2" + path
	obj := func(href string) string { b, _ := json.Marshal(map[string]string{"href": href}); return string(b) }
	for _, tc := range []struct {
		name, body, location string
		ok                   bool
	}{
		{"org href", obj(path), "", true},
		{"href and matching location", obj(path), abs, true},
		{"location only", "", abs, true},
		{"no identifier", "{}", "", false},
		{"invalid body even with location", "<html>Login</html>", abs, false},
		{"query list, not object", "[" + obj(path) + "]", "", false},
		{"conflicting identifiers", obj(path + "x"), abs, false},
		{"wrong query name", `{"query_parameters":{"query_name":"other"}}`, abs, false},
		{"cross-org", obj(strings.Replace(path, "/3/", "/4/", 1)), "", false},
		{"cross-origin", obj("https://elsewhere.test" + path), "", false},
		{"scheme-relative foreign origin", obj("//elsewhere.test" + path), "", false},
		{"credentials", obj("https://user@example.test" + path), "", false},
		{"nested resource", obj(path + "/download"), "", false},
		{"noncanonical", obj(path + "/../other"), "", false},
		{"query or fragment", obj(path + "?next=1"), "", false},
		{"encoded separator", obj(path + "%2Fother"), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, err := client.createdTrafficQueryID([]byte(tc.body), tc.location, "mine")
			if tc.ok && (err != nil || id != "q-1") || !tc.ok && err == nil {
				t.Fatalf("query reference: id=%q err=%v", id, err)
			}
		})
	}
}

func TestFetchTrafficValidatesHTTP200AndKeepsCappedRowsOnlyOnRequest(t *testing.T) {
	const queryPath = "/api/v2/orgs/3/traffic_flows/async_queries"
	const download = `[{"src":{"ip":"10.0.0.1"},"dst":{"ip":"10.0.0.2"},"service":{"port":443,"proto":6},"num_connections":1,"timestamp_range":{"first_detected":"2026-03-01T00:00:00Z"}}]`
	for _, tc := range []struct {
		name                    string
		body, location, data    string
		keep, capped, badCreate bool
	}{
		{"valid 200", `{"href":"/orgs/3/traffic_flows/async_queries/q-1"}`, "", download, false, false, false},
		{"valid Location", "", queryPath + "/q-1", download, false, false, false},
		{"no job, one POST", "{}", "", "", false, false, true},
		{"invalid job, one POST", `{"href":"/orgs/4/traffic_flows/async_queries/q-1"}`, "", "", false, false, true},
		{"oversized, split without download", "", queryPath + "/q-1", "", false, true, false},
		{"oversized, one original job and partial download", "", queryPath + "/q-1", download, true, true, false},
		{"oversized, corrupt download not retained", "", queryPath + "/q-1", "[", true, true, false},
		{"positive matches, empty download is not complete or retained", "", queryPath + "/q-1", "[]", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("https://example.test", "3", "", "")
			matches := 1
			if tc.capped {
				matches = 220000
			}
			callbacks, posts, polls, downloads, deletes := 0, 0, 0, 0, 0
			client.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body := ""
				headers := make(http.Header)
				switch {
				case r.Method == http.MethodPost && r.URL.Path == queryPath:
					posts++
					if posts > 1 {
						t.Fatal("duplicate query submission")
					}
					var req map[string]interface{}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Fatal(err)
					}
					if _, ok := req["KeepTruncated"]; ok {
						t.Fatal("local callback in POST body")
					}
					body = tc.body
					if tc.location != "" {
						headers.Set("Location", tc.location)
					}
				case r.Method == http.MethodGet && r.URL.Path == queryPath+"/q-1":
					polls++
					body = fmt.Sprintf(`{"status":"completed","matches_count":%d,"flows_count":1}`, matches)
				case r.Method == http.MethodGet && r.URL.Path == queryPath+"/q-1/download":
					downloads++
					body = tc.data
				case r.Method == http.MethodDelete && r.URL.Path == queryPath+"/q-1":
					deletes++
				default:
					t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
				}
				return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			req := AsyncQueryRequest{StartDate: "2026-03-01T00:00:00Z", KeepTruncated: func(m, a int) bool {
				callbacks++
				if m != 220000 || a != 1 {
					t.Fatalf("unexpected capped result counts: %d %d", m, a)
				}
				return tc.keep
			}}
			flows, err := client.FetchDayOfTraffic(context.Background(), req, nil)
			if posts != 1 {
				t.Fatalf("posted %d times", posts)
			}
			if tc.badCreate {
				if !errors.Is(err, ErrUnusableQueryResponse) || !strings.Contains(err.Error(), "HTTP 200") || deletes+polls+downloads != 0 {
					t.Fatalf("invalid reference followed or retried: %v", err)
				}
				return
			}
			if polls != 1 || deletes != 1 {
				t.Fatalf("polls=%d, deletes=%d", polls, deletes)
			}
			if !tc.capped {
				if err != nil || len(flows) != 1 || downloads != 1 || callbacks != 0 {
					t.Fatalf("bad ordinary result: %v", err)
				}
				return
			}
			if callbacks != 1 {
				t.Fatalf("expected one truncation decision, got %d", callbacks)
			}
			if tc.keep && tc.data != download {
				wantDownloads := 1
				if tc.data == "[" { // premature EOF: retry the GET on this job, never POST again
					wantDownloads = maxResultDownloadAttempts
				}
				if err == nil || errors.Is(err, ErrQueryResultTruncated) || len(flows) != 0 || downloads != wantDownloads {
					t.Fatalf("bad incomplete download: %d downloads, err=%v", downloads, err)
				}
				return
			}
			var capped *TruncatedQueryError
			if !errors.As(err, &capped) || !errors.Is(err, ErrQueryResultTruncated) || capped.Matches != matches || capped.Available != 1 || capped.Limit != 200000 || capped.Retained != tc.keep {
				t.Fatalf("wrong truncation metadata: %+v", err)
			}
			if tc.keep && (downloads != 1 || len(flows) != 1) || !tc.keep && (downloads != 0 || len(flows) != 0) {
				t.Fatalf("downloads=%d, rows=%d", downloads, len(flows))
			}
		})
	}
}
