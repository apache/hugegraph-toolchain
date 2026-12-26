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
	"bytes"
	"context"
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var observationISO = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2})(?::([0-9]{2})(?:\.([0-9]+))?)?(Z|[+-][0-9]{2}:?[0-9]{2})$`)
var observationTimeShape = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[^\n\r\x{2028}\x{2029}]*(?:Z|[+-][0-9]{2}:?[0-9]{2})$`)

// Date.parse normalizes overflow days and 24:00, and truncates at milliseconds.
// Leave exceptionally spelled, host-dependent dates to their original reader.
func observationMillis(s string) (float64, error) {
	m := observationISO.FindStringSubmatch(s)
	if m == nil {
		if observationTimeShape.MatchString(s) {
			return 0, errProtocolCompatibility
		}
		return math.NaN(), nil
	}
	integer := func(v string) int { n, _ := strconv.Atoi(v); return n }
	year, month, day := integer(m[1]), integer(m[2]), integer(m[3])
	h, min, sec := integer(m[4]), integer(m[5]), integer(m[6])
	ms := integer((m[7] + "000")[:3])
	if month < 1 || month > 12 || day < 1 || day > 31 || h > 24 || min > 59 || sec > 59 || h == 24 && (min+sec+ms != 0) {
		return math.NaN(), nil
	}
	offset := 0
	if zone := m[8]; zone != "Z" {
		zh, zm := integer(zone[1:3]), integer(zone[len(zone)-2:])
		if zh > 23 || zm > 59 {
			return math.NaN(), nil
		}
		offset = zh*60 + zm
		if zone[0] == '-' {
			offset = -offset
		}
	}
	return float64(time.Date(year, time.Month(month), day, h, min-offset, sec, ms*1e6, time.UTC).UnixMilli()), nil
}

type hostObservation struct {
	time float64
	swap string
}

var swapUint = regexp.MustCompile(`^(?:0|[1-9][0-9]{0,18})$`)
var procSwap = regexp.MustCompile(`(?:^|[\r\n\x{2028}\x{2029}])SwapTotal:[\s\v\p{Zs}\x{2028}\x{2029}\x{feff}]+([0-9]+) kB(?:$|[\r\n\x{2028}\x{2029}])`)

func observationSwap(v any) string {
	switch value := v.(type) {
	case string:
		if swapUint.MatchString(value) {
			return value
		}
	case float64:
		if withinInt(value, 0, maxJSSafeInteger) {
			return strconv.FormatUint(uint64(value), 10)
		}
	}
	return ""
}

func readHostObservations(ctx context.Context, raw []byte, format string) ([]hostObservation, error) {
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		return nil, observationError("truncated host sample input")
	}
	raw = bytes.TrimRightFunc(raw, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\u2028\u2029\ufeff", r)
	})
	if len(raw) == 0 {
		return nil, nil
	}
	if bytes.Count(raw, []byte{'\n'}) >= 20000 {
		return nil, observationError("sample count/line budget")
	}
	lines := bytes.Split(raw, []byte{'\n'})
	for _, line := range lines {
		if len(line) == 0 || len(line) > 65536 {
			return nil, observationError("sample count/line budget")
		}
	}
	host := make([]hostObservation, 0, len(lines))
	ordered := true
	for _, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var row map[string]any
		if !utf8.Valid(line) || unpairedJSONSurrogate(line) || json.Unmarshal(line, &row) != nil || row == nil {
			return nil, errProtocolCompatibility
		}
		var sample hostObservation
		if format == "http-resource-collector-v1" {
			if row["schemaVersion"] != 1.0 || row["kind"] != "http-resource-sample" {
				return nil, observationError("resource sample identity")
			}
			s, _ := row["observedAt"].(string)
			var err error
			if sample.time, err = observationMillis(s); err != nil {
				return nil, err
			}
			sample.swap = observationSwap(evidenceChild(evidenceChild(row, "host"), "memoryBytes")["SwapTotal"])
		} else {
			stamp := row["atUnix"]
			if format == "http-standalone-observer-v1" {
				stamp = row["time"]
				text, _ := row["hostMemory"].(string)
				if m := procSwap.FindStringSubmatch(text); m != nil {
					sample.swap = "enabled"
					if strings.Trim(m[1], "0") == "" {
						sample.swap = "0"
					}
				}
			} else {
				sample.swap = observationSwap(row["swapTotalBytes"])
			}
			switch v := stamp.(type) {
			case float64:
				sample.time = v * 1000
			case string:
				sample.time = cliNumber(v) * 1000
			case nil:
			case bool:
				if v {
					sample.time = 1000
				}
			default:
				return nil, errProtocolCompatibility
			}
		}
		if !(sample.time > 0) || math.IsInf(sample.time, 0) {
			return nil, observationError("host sample timestamp")
		}
		if len(host) > 0 && sample.time <= host[len(host)-1].time {
			ordered = false
		}
		host = append(host, sample)
	}
	if !ordered {
		return nil, observationError("host wall-clock reversal/duplicate timestamp")
	}
	return host, nil
}

func swapObservation(host []hostObservation, start, end, gap float64) json.RawMessage {
	last := sort.Search(len(host), func(i int) bool { return host[i].time >= end })
	// The original scan stops at the first sample at/after end.
	first := sort.Search(min(last+1, len(host)), func(i int) bool { return host[i].time > start }) - 1
	if first < 0 || last == len(host) || first >= last {
		return json.RawMessage(`{"status":"unknown","reason":"sample-range-does-not-enclose-window"}`)
	}
	maximum := 0.0
	missing, enabled := false, false
	for i := first; i <= last; i++ {
		if i > first {
			maximum = max(maximum, host[i].time-host[i-1].time)
		}
		missing = missing || host[i].swap == ""
		enabled = enabled || host[i].swap != "0"
	}
	if missing || maximum > gap {
		reason := "swap-metric-unavailable"
		if maximum > gap {
			reason = "sample-gap"
		}
		return orderedObjectJSON(map[string]any{"status": "unknown", "reason": reason, "maximumGapMs": maximum}, "status reason maximumGapMs")
	}
	status := "sampled-disabled"
	if enabled {
		status = "enabled-in-covering-samples"
	}
	return orderedObjectJSON(map[string]any{"status": status, "samples": last - first + 1, "maximumGapMs": maximum}, "status samples maximumGapMs")
}
