package illumio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const maxResultDownloadAttempts = 3

type trafficQueryCounters struct {
	accepted, polls, downloads, retries atomic.Int64
	waitTime, downloadTime              atomic.Int64
}

// One Client is created per extraction. Durations are worker-time sums, not
// extra wall-clock time: simultaneous workers may be waiting/downloading.
func (c *Client) TrafficQueryStatistics() string {
	s := &c.trafficStats
	return fmt.Sprintf("PCE query totals: accepted jobs=%d; status checks=%d; result downloads attempted=%d (same-job retries=%d); cumulative wait for job status=%s; cumulative result download/retry time=%s. Worker times overlap.",
		s.accepted.Load(), s.polls.Load(), s.downloads.Load(), s.retries.Load(),
		time.Duration(s.waitTime.Load()).Round(time.Millisecond), time.Duration(s.downloadTime.Load()).Round(time.Millisecond))
}

// Supports both forms of Retry-After (delay seconds or an HTTP date).
func pceRetryDelay(raw string, now time.Time) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if n, err := strconv.ParseUint(raw, 10, 63); err == nil {
		if n > uint64((1<<63-1)/int64(time.Second)) {
			return time.Duration(1<<63 - 1), true
		}
		return time.Duration(n) * time.Second, true
	}
	if until, err := http.ParseTime(raw); err == nil {
		return max(0, until.Sub(now)), true
	}
	return 0, false
}

func (c *Client) observeRetryAfter(resp *http.Response, now time.Time) {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
		return
	}
	delay, valid := pceRetryDelay(resp.Header.Get("Retry-After"), now)
	if !valid {
		if resp.StatusCode != http.StatusTooManyRequests {
			return
		}
		delay = time.Minute
	}
	until := now.Add(delay)
	c.Mu.Lock()
	if until.After(c.CooldownUntil) {
		c.CooldownUntil = until
	}
	c.Mu.Unlock()
}

func waitForTraffic(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

func (c *Client) awaitTrafficJob(ctx context.Context, path string, logFn func(string)) (AsyncQueryStatus, error) {
	start := time.Now()
	defer func() { c.trafficStats.waitTime.Add(int64(time.Since(start))) }()
	delay := 5 * time.Second
	var lastHeartbeat time.Time
	var lastStatus string
	for {
		if err := ctx.Err(); err != nil {
			return AsyncQueryStatus{}, err
		}
		c.trafficStats.polls.Add(1)
		data, code, headers, err := c.requestWithHeaders(ctx, http.MethodGet, path, nil, nil)
		now := time.Now()
		state := ""
		if err == nil && code == http.StatusOK {
			var status AsyncQueryStatus
			if err := json.Unmarshal(data, &status); err != nil {
				return AsyncQueryStatus{}, fmt.Errorf("decode PCE query status: %w", err)
			}
			state = strings.ToLower(strings.TrimSpace(status.Status))
			if state == "" {
				state = "unknown"
			}
			if logFn != nil && (state != lastStatus || lastHeartbeat.IsZero() || now.Sub(lastHeartbeat) >= asyncQueryHeartbeatPeriod) {
				countDetails := ""
				if status.MatchesCount > 0 || status.FlowsCount > 0 {
					countDetails = fmt.Sprintf(" (matches=%d, available=%d)", status.MatchesCount, status.FlowsCount)
				}
				logFn(fmt.Sprintf("PCE async query status %s after %s%s.", state, now.Sub(start).Round(time.Second), countDetails))
				lastHeartbeat = now
				lastStatus = state
			}
			switch state {
			case "completed":
				return status, nil
			case "failed":
				return AsyncQueryStatus{}, fmt.Errorf("PCE query failed")
			}
		} else if logFn != nil && (lastHeartbeat.IsZero() || now.Sub(lastHeartbeat) >= asyncQueryHeartbeatPeriod) {
			logFn(fmt.Sprintf("PCE async query status check is retrying after %s (HTTP %d, error=%v).", now.Sub(start).Round(time.Second), code, err))
			lastHeartbeat = now
		}
		// Only shorten waits for active jobs. Queued/unknown jobs and errors
		// keep the original gradual backoff; never undercut a server hint.
		if state == "working" || state == "running" {
			delay = min(delay, 10*time.Second)
		}
		next := delay
		if hint, ok := pceRetryDelay(headers.Get("Retry-After"), now); ok {
			next = max(next, hint)
		}
		if err := waitForTraffic(ctx, next); err != nil {
			return AsyncQueryStatus{}, err
		}
		delay = min(delay+delay/2, 30*time.Second)
	}
}

type trafficBodyReadError struct{ error }

func (e *trafficBodyReadError) Unwrap() error { return e.error }

// Do not retry semantic/JSON validation errors as if they were transient
// transport errors. An EOF in an unfinished array is safe to re-download.
func isTransientDownload(code int, err error) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	if code != 0 && code != http.StatusOK {
		return false
	}
	var netErr *net.OpError
	var brokenBody *trafficBodyReadError
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, &netErr) || errors.As(err, &brokenBody)
}

func (c *Client) downloadExistingTrafficJob(ctx context.Context, path string, blockedOnly bool, logFn func(string), available int) ([]TrafficFlow, int, error) {
	start := time.Now()
	defer func() { c.trafficStats.downloadTime.Add(int64(time.Since(start))) }()
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		c.trafficStats.downloads.Add(1)
		if attempt > 1 {
			c.trafficStats.retries.Add(1)
		}
		// A fresh decoder and fresh slice per GET; no data from a failed
		// attempt is returned or merged with the fully validated download.
		rows, code, err := c.downloadTrafficFlows(ctx, path, blockedOnly, logFn, available)
		if ctx.Err() != nil && (err != nil || code != http.StatusOK) {
			return nil, code, ctx.Err()
		}
		if err == nil && code == http.StatusOK {
			return rows, code, nil
		}
		if attempt >= maxResultDownloadAttempts || !isTransientDownload(code, err) {
			return nil, code, err
		}
		if logFn != nil {
			logFn(fmt.Sprintf("Retrying download from the same completed PCE job (%d/%d, HTTP %d); no rows from the failed download were retained.", attempt+1, maxResultDownloadAttempts, code))
		}
		// Any longer Retry-After/cooldown is also observed when opening the GET.
		if err := waitForTraffic(ctx, time.Duration(attempt)*time.Second); err != nil {
			return nil, code, err
		}
	}
}
