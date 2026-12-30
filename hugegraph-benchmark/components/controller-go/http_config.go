// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package main

import (
	"encoding/json"
	"math"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
)

type configAddress struct {
	origin, scheme, path         string
	credentials, query, fragment bool
}

// Web URLs which require WHATWG-specific host or path normalization go to
// the compatibility reader before a profile can be published.
func configURL(s string) (configAddress, bool) {
	var a configAddress
	if strings.ContainsAny(s, "\\\r\n\t") {
		return a, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return a, false
	}
	scheme := u.Scheme
	if scheme != "http" && scheme != "https" && scheme != "ftp" {
		return a, false
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.Is6() != strings.HasPrefix(u.Host, "[") {
			return a, false
		}
		host = ip.String()
		if ip.Is6() {
			host = "[" + host + "]"
		}
	} else if strings.ContainsAny(u.Host, "[]") || !graphPreviewDNS.MatchString(host) || strings.Contains(host, "xn--") {
		return a, false
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return a, false
		}
		if !(scheme == "http" && number == 80 || scheme == "https" && number == 443 || scheme == "ftp" && number == 21) {
			host += ":" + strconv.FormatUint(number, 10)
		}
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	for _, segment := range strings.Split(path, "/") {
		switch strings.ReplaceAll(strings.ToLower(segment), "%2e", ".") {
		case ".", "..":
			return a, false
		}
	}
	pass, _ := u.User.Password()
	return configAddress{origin: scheme + "://" + host, scheme: scheme, path: path, credentials: u.User.Username() != "" || pass != "", query: u.RawQuery != "", fragment: u.Fragment != ""}, true
}

type configProblem struct {
	Code     string          `json:"code"`
	Message  string          `json:"message"`
	ExitCode int             `json:"exitCode"`
	Details  json.RawMessage `json:"details,omitempty"`
}

func (p *configProblem) Error() string { return p.Message }
func invalidConfig(code, text string) error {
	return &configProblem{Code: code, Message: text, ExitCode: 2}
}

type configCase struct {
	ID          string
	RequestPool []struct{ ID, URL string }
}
type configLoad struct {
	ID, Model     string
	RatePerSecond float64
}
type configClock struct {
	Spec struct{ StartupMs, ExchangeMs, FinishMs, WallMs, MaxRawBytes, MaxFrameBytes int64 }
}
type configBinding struct {
	SuiteID, Version, BundleSha256, Coverage string
	CaseIDs                                  []string
	TraversalSource                          string
}
type httpConfig struct {
	SchemaVersion                                                                                   int
	Endpoint                                                                                        string
	Graph                                                                                           json.RawMessage
	Cases                                                                                           []json.RawMessage
	Loads                                                                                           []configLoad
	ServiceChecks                                                                                   bool
	Repeats, WarmupMs, DurationMs, DrainMs, RequestTimeoutMs, MaxRequestsPerPhase, MaxResponseBytes int64
	Executor                                                                                        json.RawMessage
	ClockReference                                                                                  *configClock
	Benchmark                                                                                       *configBinding
}

// Zod's two refinements on the exchange budget are structural diagnostics,
// also used when reading suite settings. Leave their issue arrays intact.
func configClockShape(ref *configClock) bool {
	if ref == nil {
		return true
	}
	s := ref.Spec
	return s.StartupMs+2*s.ExchangeMs+s.FinishMs <= s.WallMs && 4*s.MaxFrameBytes <= s.MaxRawBytes
}

func (p *httpConfig) cost() profileCost {
	cost := profileCost{Cases: int64(len(p.Cases)), Loads: int64(len(p.Loads)), Repeats: p.Repeats, WarmupMs: p.WarmupMs, DurationMs: p.DurationMs, DrainMs: p.DrainMs, RequestTimeoutMs: p.RequestTimeoutMs, ServiceChecks: p.ServiceChecks}
	if p.ClockReference != nil {
		s := p.ClockReference.Spec
		cost.Reference = &struct{ WallMs, FinishMs int64 }{s.WallMs, s.FinishMs}
	}
	return cost
}

func (p *httpConfig) validate(raw json.RawMessage, inspecting bool) error {
	if err := p.validateBase(raw, inspecting); err != nil || p.SchemaVersion != 2 {
		return err
	}
	return p.validateGoBudget(raw)
}

func (p *httpConfig) validateGoBudget(raw json.RawMessage) error {
	t := p.cost().timing()
	clockBytes := int64(65536)
	var e struct{ HostIdentityGate bool }
	if json.Unmarshal(p.Executor, &e) != nil {
		return errProtocolCompatibility
	}
	var gateMs int64
	if e.HostIdentityGate {
		gateMs = 20000 * t.Sessions
		clockBytes += 2*65536 + 2*4096
	}
	if t.DeadlineMs+gateMs > 3600000 {
		return invalidConfig("HTTP_GO_TIME_BUDGET", "Go workflow plus live identity gates exceeds one hour; split the profile")
	}
	if p.Graph != nil {
		for _, c := range p.Cases {
			if len(raw)+len(c)+len(`{"profile":,"case":}`) > 4<<20-4096 {
				return invalidConfig("GRAPH_REQUEST_METADATA", "Frozen Go request exceeds 4 MiB; reduce the declared pool before a new experiment")
			}
		}
	}
	if int64(len(raw))*t.Units+t.Sessions*clockBytes > 32<<20 {
		return invalidConfig("HTTP_GO_METADATA_BUDGET", "Go requests and bounded identity metadata exceed 32 MiB; split the profile")
	}
	return nil
}

// Stage publication checks the common HTTP budget. The Go executor's extra
// registration and metadata limits are checked when its child run is prepared.
func (p *httpConfig) validateBase(raw json.RawMessage, inspecting bool) error {
	if !configClockShape(p.ClockReference) {
		return errProtocolCompatibility
	}
	cases := make([]configCase, len(p.Cases))
	pooled := false
	for i, r := range p.Cases {
		if json.Unmarshal(r, &cases[i]) != nil {
			return errProtocolCompatibility
		}
		pooled = pooled || cases[i].RequestPool != nil
	}
	if inspecting && p.SchemaVersion == 1 && (p.Graph != nil || pooled) {
		return invalidConfig("GRAPH_EXECUTOR", "Graph queries require Go profile v2")
	}
	address, ok := configURL(p.Endpoint)
	if !ok {
		return errProtocolCompatibility
	}
	if (address.scheme != "http" && address.scheme != "https") || address.credentials || address.query || address.fragment {
		return invalidConfig("HTTP_ENDPOINT_INVALID", "Use an HTTP(S) endpoint without credentials, query or fragment")
	}
	if pooled && p.Graph == nil {
		return invalidConfig("GRAPH_EXECUTOR", "Graph request pools require the Go executor and graph binding")
	}
	for _, c := range cases {
		seen := map[string]bool{}
		for _, r := range c.RequestPool {
			if seen[r.ID] {
				return invalidConfig("GRAPH_DUPLICATE_PARAMETER", "Parameter IDs must be unique per case")
			}
			seen[r.ID] = true
		}
		for _, r := range c.RequestPool {
			request, ok := configURL(r.URL)
			if !ok {
				return errProtocolCompatibility
			}
			if request.origin != address.origin || request.credentials || request.fragment {
				return invalidConfig("GRAPH_REQUEST_ORIGIN", "Frozen graph requests must stay on the target origin")
			}
		}
	}
	ids := map[string]bool{}
	for _, c := range cases {
		if ids[c.ID] {
			return invalidConfig("HTTP_DUPLICATE_ID", "Case and load IDs must be unique within their collection")
		}
		ids[c.ID] = true
	}
	clear(ids)
	for _, l := range p.Loads {
		if ids[l.ID] {
			return invalidConfig("HTTP_DUPLICATE_ID", "Case and load IDs must be unique within their collection")
		}
		ids[l.ID] = true
	}
	for _, l := range p.Loads {
		if l.Model == "open" && math.Ceil(float64(max(p.WarmupMs, p.DurationMs))*l.RatePerSecond/1000) > float64(p.MaxRequestsPerPhase) {
			return invalidConfig("HTTP_REQUEST_BUDGET", "Open arrival schedule exceeds maxRequestsPerPhase")
		}
	}
	cost := p.cost()
	clockBytes := int64(65536)
	if p.ClockReference != nil {
		s := p.ClockReference.Spec
		run := p.DurationMs + p.DrainMs
		if p.WarmupMs > 0 {
			run += p.WarmupMs + p.DrainMs
		}
		var probe int64
		if p.ServiceChecks {
			probe = p.RequestTimeoutMs + p.DrainMs
		}
		if s.WallMs < s.StartupMs+2*s.ExchangeMs+s.FinishMs+max(run, probe)+1000 {
			return invalidConfig("HTTP_CLOCK_REFERENCE_TIME_BUDGET", "Clock reference wall budget must cover exchanges, the largest run/probe including drain, and cleanup")
		}
		clockBytes = 4*s.MaxRawBytes + 131072
	}
	t := cost.timing()
	if t.DeadlineMs > 3600000 {
		return invalidConfig("HTTP_TIME_BUDGET", "This profile exceeds the one-hour workflow bound; split the profile")
	}
	baseBytes := len(raw)
	if p.SchemaVersion == 2 {
		baseBytes -= len(p.Executor) + len(`,"executor":`)
	}
	if int64(baseBytes)*t.Units+t.Sessions*clockBytes > 32<<20 {
		return invalidConfig("HTTP_METADATA_BUDGET", "Request and bounded phase clock metadata exceed 32 MiB; split the profile")
	}

	return nil
}

func (p *httpConfig) verifySuite(s *httpSuite) error {
	b := p.Benchmark
	ids := map[string]bool{}
	var largest int
	valid := b.SuiteID == s.ID && b.Version == s.Version && b.BundleSha256 == s.SHA && len(b.CaseIDs) == len(p.Cases)
	for i, id := range b.CaseIDs {
		if !valid || ids[id] {
			valid = false
			break
		}
		ids[id] = true
		found := false
		for j, c := range s.Cases {
			if c.ID != id {
				continue
			}
			body, err := httpCaseBody(c.Body, b.TraversalSource)
			if err != nil {
				return err
			}
			c.Body = body
			expected, _ := jsJSON(c)
			var a, v any
			if json.Unmarshal(expected, &a) != nil || json.Unmarshal(p.Cases[i], &v) != nil || !reflect.DeepEqual(a, v) {
				break
			}
			var q struct{ Answer suiteAnswer }
			if json.Unmarshal(s.Questions[j], &q) != nil {
				return errProtocolCompatibility
			}
			largest = max(largest, q.Answer.Bytes)
			found = true
			break
		}
		valid = found
	}
	coverage := "subset"
	if len(ids) == len(s.Cases) {
		coverage = "full"
	}
	if !valid || b.Coverage != coverage {
		return invalidConfig("HTTP_SUITE_PROFILE_MISMATCH", "Suite identity, coverage, request or exact answer changed")
	}
	u, ok := configURL(p.Endpoint)
	if !ok {
		return errProtocolCompatibility
	}
	if u.path != "/gremlin" {
		return invalidConfig("HTTP_SUITE_ENDPOINT", "HTTP Serving v0.1 requires the /gremlin endpoint")
	}
	if p.MaxResponseBytes < int64(largest+4096) {
		return invalidConfig("HTTP_SUITE_RESPONSE_BUDGET", "Response cap must cover result data plus 4096 envelope bytes")
	}
	return nil
}
