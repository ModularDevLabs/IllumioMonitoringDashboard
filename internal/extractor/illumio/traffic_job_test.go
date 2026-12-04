package illumio

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func testJobResponse(status int, body, hint string) *http.Response {
	h := make(http.Header)
	if hint != "" {
		h.Set("Retry-After", hint)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func TestAcceptedJobPollingAndSameJobDownloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := NewClient("https://pce.example", "1", "fixture", "test")
		var creates, downloads, deletes int
		var pollTimes, downloadTimes []time.Time
		const id = "/api/v2/orgs/1/traffic_flows/async_queries/one-job"
		const row = `{"src":{"ip":"192.0.2.2"},"num_connections":7,"timestamp_range":{"first_detected":"2026-01-01T00:00:00Z"}}`
		client.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodPost:
				creates++
				return testJobResponse(201, `{"href":"`+id+`"}`, ""), nil
			case r.Method == http.MethodGet && r.URL.Path == id:
				pollTimes = append(pollTimes, time.Now())
				switch n := len(pollTimes); {
				case n < 4:
					return testJobResponse(200, `{"status":"queued"}`, ""), nil
				case n == 4:
					return testJobResponse(200, `{"status":"working"}`, "17"), nil
				case n < 7:
					return testJobResponse(200, `{"status":"working"}`, ""), nil
				default:
					return testJobResponse(200, `{"status":"completed","matches_count":1,"flows_count":1}`, ""), nil
				}
			case r.Method == http.MethodGet && r.URL.Path == id+"/download":
				downloads++
				downloadTimes = append(downloadTimes, time.Now())
				switch downloads {
				case 1:
					resp := testJobResponse(200, "", "")
					resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("["+row+","), iotest.ErrReader(errors.New("simulated HTTP/2 stream reset"))))
					return resp, nil // one full row followed by a broken transport
				case 2:
					return testJobResponse(503, "", "11"), nil
				default:
					return testJobResponse(200, "["+row+"]", ""), nil
				}
			case r.Method == http.MethodDelete && r.URL.Path == id:
				deletes++
				return testJobResponse(204, "", ""), nil
			default:
				t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
				return nil, nil
			}
		})
		rows, err := client.FetchDayOfTraffic(context.Background(), AsyncQueryRequest{StartDate: "2026-01-01T00:00:00Z"}, nil)
		if err != nil || len(rows) != 1 || rows[0].NumConnections != 7 || rows[0].SrcIP != "192.0.2.2" || creates != 1 || downloads != 3 || deletes != 1 {
			t.Fatalf("result=%+v err=%v jobs=%d downloads=%d deletes=%d", rows, err, creates, downloads, deletes)
		}
		wantDelays := []time.Duration{5 * time.Second, 7500 * time.Millisecond, 11250 * time.Millisecond, 17 * time.Second, 10 * time.Second, 10 * time.Second}
		for i, want := range wantDelays {
			if got := pollTimes[i+1].Sub(pollTimes[i]); got != want {
				t.Errorf("poll %d delay=%v want %v", i, got, want)
			}
		}
		if got := downloadTimes[2].Sub(downloadTimes[1]); got != 11*time.Second {
			t.Errorf("retry-after=%v", got)
		}
		for _, want := range []string{"accepted jobs=1", "status checks=7", "result downloads attempted=3 (same-job retries=2)", "cumulative wait for job status=1m0.75s", "cumulative result download/retry time=12s"} {
			if !strings.Contains(client.TrafficQueryStatistics(), want) {
				t.Errorf("missing %q from %s", want, client.TrafficQueryStatistics())
			}
		}
	})
}

func TestSameJobRetryFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      int
		body      string
		wantCount int
		cancel    bool
	}{
		{"invalid row", 200, `[{"num_connections":2}]`, 1, false},
		{"permanent HTTP response", 403, "", 1, false},
		{"repeated truncated downloads", 200, "[", 3, false},
		{"cancel while throttled", 429, "", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := NewClient("https://pce.example", "1", "fixture", "test")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				n := 0
				c.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodGet {
						t.Fatalf("unexpected method %s", r.Method)
					}
					n++
					if tc.cancel {
						time.AfterFunc(time.Second/2, cancel)
					}
					return testJobResponse(tc.code, tc.body, "3600"), nil
				})
				rows, status, err := c.downloadExistingTrafficJob(ctx, "traffic_flows/async_queries/test/download", false, nil, 0)
				if n != tc.wantCount || rows != nil || (err == nil && status == 200) || (tc.cancel && !errors.Is(err, context.Canceled)) {
					t.Fatalf("rows=%v status=%d err=%v downloads=%d", rows, status, err, n)
				}
			})
		})
	}
}

func TestCooldownNeverShortensAndUnderstandsHTTPDates(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	c := &Client{}
	c.observeRetryAfter(testJobResponse(429, "", now.Add(35*time.Second).Format(http.TimeFormat)), now)
	c.observeRetryAfter(testJobResponse(503, "", "2"), now)
	if !c.CooldownUntil.Equal(now.Add(35 * time.Second)) {
		t.Fatal(c.CooldownUntil)
	}
	c.observeRetryAfter(testJobResponse(429, "", "not a duration"), now)
	if !c.CooldownUntil.Equal(now.Add(time.Minute)) {
		t.Fatal(c.CooldownUntil)
	}
	if delay, ok := pceRetryDelay("0", now); !ok || delay != 0 {
		t.Errorf("zero hint=%s %v", delay, ok)
	}
}
