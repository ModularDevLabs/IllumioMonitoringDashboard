package illumio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// trafficWire projects one *already validated* json.Decoder row directly into
// TrafficFlow. It consumes only fields used by the extractor, preserving exact
// case-sensitive member names and last-member-wins semantics. Nonstandard
// optional types take the historical map-based path unchanged.
type trafficWire struct {
	b      []byte
	i      int
	legacy bool
}

func (p *trafficWire) spaces() {
	for p.i < len(p.b) && p.b[p.i] <= ' ' {
		p.i++
	}
}

// quoted returns the contents (still JSON-escaped) of a validated string.
func (p *trafficWire) quoted() ([]byte, bool) {
	start := p.i + 1
	end := start + bytes.IndexByte(p.b[start:], '"')
	escaped := bytes.IndexByte(p.b[start:end], '\\') >= 0
	if escaped {
		end = start
		for p.b[end] != '"' {
			if p.b[end] == '\\' {
				end++
			}
			end++
		}
	}
	p.i = end + 1
	return p.b[start:end], escaped
}

func (p *trafficWire) text() string {
	if p.b[p.i] != '"' {
		p.legacy = true
		return ""
	}
	start := p.i
	value, escaped := p.quoted()
	if !escaped && utf8.Valid(value) {
		return string(value)
	}
	var result string
	// Keep encoding/json's escape and invalid UTF-8 replacement behavior.
	if json.Unmarshal(p.b[start:p.i], &result) != nil {
		p.legacy = true
	}
	return result
}

func (p *trafficWire) object(field func([]byte)) {
	if p.b[p.i] != '{' {
		p.legacy = true
		return
	}
	p.i++
	p.spaces()
	for p.b[p.i] != '}' {
		key, escaped := p.quoted()
		if escaped {
			p.legacy = true
			return
		}
		p.spaces()
		p.i++
		p.spaces() // colon
		field(key)
		if p.legacy {
			return
		}
		p.spaces()
		if p.b[p.i] != ',' {
			break
		}
		p.i++
		p.spaces()
	}
	p.i++
}

func (p *trafficWire) numberBytes() []byte {
	start := p.i
	for p.i < len(p.b) {
		ch := p.b[p.i]
		if !(ch >= '0' && ch <= '9' || ch == '.' || ch == '+' || ch == '-' || ch == 'e' || ch == 'E') {
			break
		}
		p.i++
	}
	return p.b[start:p.i]
}
func (p *trafficWire) number() int {
	literal := p.numberBytes()
	// Match JSON -> float64 -> int used by the original decoder, including
	// fractional truncation and rounding of integers larger than 2^53.
	value, err := strconv.ParseFloat(string(literal), 64)
	if err != nil {
		p.legacy = true
	}
	return int(value)
}

// Skip an unused member without materializing its subtree. Rare potentially
// overflowing numbers go through the original decoder, which rejects float64
// overflow even in ignored fields. Nesting uses a depth counter, not recursion.
func (p *trafficWire) skip() {
	depth := 0
	for {
		switch c := p.b[p.i]; {
		case c == '"':
			p.quoted()
		case c == '{' || c == '[':
			depth++
			p.i++
		case c == '}' || c == ']':
			depth--
			p.i++
		case c == 'n' || c == 't':
			p.i += 4
		case c == 'f':
			p.i += 5
		case c == '-' || c >= '0' && c <= '9':
			n := p.numberBytes()
			if len(n) > 300 || bytes.IndexAny(n, "eE") >= 0 {
				p.legacy = true
				return
			}
		default:
			p.i++
		}
		if depth == 0 {
			return
		}
	}
}

type wireEndpoint struct {
	ip, fqdn, href string
	labels         []FlowLabel
}

func (p *trafficWire) endpoint() (ep wireEndpoint) {
	p.object(func(key []byte) {
		switch string(key) {
		case "ip":
			ep.ip = p.text()
		case "fqdn":
			ep.fqdn = p.text()
		case "workload":
			ep.href, ep.labels = "", nil // Duplicate object replaces, never merges.
			p.object(func(key []byte) {
				switch string(key) {
				case "href":
					ep.href = p.text()
				case "labels":
					ep.labels = p.labels()
				default:
					p.skip()
				}
			})
		default:
			p.skip()
		}
	})
	return ep
}
func (p *trafficWire) labels() []FlowLabel {
	if p.b[p.i] != '[' {
		p.legacy = true
		return nil
	}
	p.i++
	p.spaces()
	var labels []FlowLabel
	for p.b[p.i] != ']' {
		var label FlowLabel
		p.object(func(key []byte) {
			switch string(key) {
			case "key":
				label.Key = p.text()
			case "value":
				label.Value = p.text()
			default:
				p.skip()
			}
		})
		if p.legacy {
			return nil
		}
		if label.Key != "" || label.Value != "" {
			if labels == nil {
				labels = make([]FlowLabel, 0, 4)
			}
			labels = append(labels, label)
		}
		p.spaces()
		if p.b[p.i] != ',' {
			break
		}
		p.i++
		p.spaces()
	}
	p.i++
	return labels
}

func decodeTrafficRow(data []byte, rowIndex int, blockedOnly bool) (TrafficFlow, error) {
	p := trafficWire{b: data}
	p.spaces()
	var flow TrafficFlow
	var first, last string
	var hasFirst, hasLast bool
	p.object(func(key []byte) {
		switch string(key) {
		case "src":
			ep := p.endpoint()
			flow.SrcIP, flow.SrcWorkloadHref, flow.SrcLabels = ep.ip, ep.href, ep.labels
		case "dst":
			ep := p.endpoint()
			flow.DstIP, flow.DstFQDN, flow.DstWorkloadHref, flow.DstLabels = ep.ip, ep.fqdn, ep.href, ep.labels
		case "service":
			flow.DstPort, flow.Proto, flow.ProcessName = 0, 0, ""
			p.object(func(key []byte) {
				switch string(key) {
				case "port":
					flow.DstPort = p.number()
				case "proto":
					flow.Proto = p.number()
				case "process_name":
					flow.ProcessName = p.text()
				default:
					p.skip()
				}
			})
		case "num_connections":
			flow.NumConnections = p.number()
		case "policy_decision":
			flow.PolicyDecision = strings.ToLower(strings.TrimSpace(p.text()))
		case "draft_policy_decision":
			flow.DraftDecision = strings.ToLower(strings.TrimSpace(p.text()))
		case "timestamp_range":
			hasFirst, hasLast = false, false
			p.object(func(key []byte) {
				switch string(key) {
				case "first_detected":
					first, hasFirst = p.text(), true
				case "last_detected":
					last, hasLast = p.text(), true
				default:
					p.skip()
				}
			})
		default:
			p.skip()
		}
	})
	if p.legacy {
		var row map[string]interface{}
		if err := json.Unmarshal(data, &row); err != nil {
			return TrafficFlow{}, fmt.Errorf("decode PCE query result: %w", err)
		}
		return parseTrafficFlowRow(row, rowIndex, blockedOnly)
	}
	if hasFirst {
		t, err := time.Parse(time.RFC3339, first)
		if err != nil {
			return TrafficFlow{}, fmt.Errorf("decode PCE result row %d first_detected: %w", rowIndex, err)
		}
		flow.FirstDetected = t
	}
	if hasLast {
		t, err := time.Parse(time.RFC3339, last)
		if err != nil {
			return TrafficFlow{}, fmt.Errorf("decode PCE result row %d last_detected: %w", rowIndex, err)
		}
		flow.LastDetected = t
	}
	if flow.FirstDetected.IsZero() {
		return TrafficFlow{}, fmt.Errorf("PCE result row %d is missing first_detected", rowIndex)
	}
	if flow.LastDetected.IsZero() {
		flow.LastDetected = flow.FirstDetected
	}
	if flow.PolicyDecision == "" {
		flow.PolicyDecision = "unknown"
		if blockedOnly {
			flow.PolicyDecision = "blocked"
		}
	}
	return flow, nil
}

func trafficInitialCapacity(hints []int) int {
	// Count hints do not limit result size or reserve arbitrarily large buffers.
	if len(hints) == 0 {
		return 0
	}
	return min(max(hints[0], 0), 8192)
}
