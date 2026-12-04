package illumio

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var trafficJobID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._~-]*$`)

// Only poll, download and delete resources in this PCE's own organization
// and async query collection. A 200 alone is not proof of job creation,
// e.g. proxies can return a login page with that status.
func (c *Client) createdTrafficQueryID(data []byte, location, expectedName string) (string, error) {
	var info struct {
		Href            string `json:"href"`
		QueryParameters struct {
			QueryName string `json:"query_name"`
		} `json:"query_parameters"`
	}
	if body := bytes.TrimSpace(data); len(body) != 0 {
		if body[0] != '{' || json.Unmarshal(body, &info) != nil {
			return "", errors.New("expected a JSON query object")
		}
		if info.QueryParameters.QueryName != "" && info.QueryParameters.QueryName != expectedName {
			return "", errors.New("PCE identified a different query name")
		}
	}

	referenceID := func(href string) (string, error) {
		u, err := url.Parse(href)
		if err != nil || strings.ContainsAny(href, "?#%") || u.User != nil || u.Opaque != "" {
			return "", errors.New("invalid query resource reference")
		}
		if u.IsAbs() {
			if _, err := c.validateRequestURL(href); err != nil {
				return "", errors.New("unexpected query resource origin")
			}
		} else if u.Host != "" || !strings.HasPrefix(href, "/") {
			return "", errors.New("expected a query resource path")
		}
		path := strings.TrimPrefix(u.Path, "/api/v2")
		id, ok := strings.CutPrefix(path, "/orgs/"+c.OrgID+"/traffic_flows/async_queries/")
		if !ok || !trafficJobID.MatchString(id) {
			return "", errors.New("resource was not a traffic query in the configured organization")
		}
		return id, nil
	}
	id := ""
	for _, reference := range []string{info.Href, location} {
		if reference == "" {
			continue
		}
		candidate, err := referenceID(reference)
		if err != nil {
			return "", err
		}
		if id != "" && candidate != id {
			return "", errors.New("query href and Location identify different jobs")
		}
		id = candidate
	}
	if id == "" {
		return "", errors.New("missing query href or Location")
	}
	return id, nil
}
