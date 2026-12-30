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
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Both the planner and the provider use the same witness. Preserve the
// reference's edge order when several shortest paths have the same length.
func calibrationPath(rule traceRule, edges []any) ([]any, error) {
	if rule.distance < 0 {
		return []any{}, nil
	}
	// Retain only edges that can reach the target in exactly the remaining
	// number of steps. A high-degree dead end must not expand every walk.
	next := make([]map[string][]string, rule.distance+1)
	next[0] = map[string][]string{rule.target: nil}
	for depth := 1; depth <= rule.distance; depth++ {
		next[depth] = map[string][]string{}
		seen := map[[2]string]bool{}
		for _, v := range edges {
			pair := v.([]any)
			u, to := pair[0].(string), pair[1].(string)
			key := [2]string{u, to}
			if _, ok := next[depth-1][to]; ok && u != to && !seen[key] {
				next[depth][u] = append(next[depth][u], to)
				seen[key] = true
			}
		}
	}
	path := []any{rule.source}
	var find func(string) bool
	find = func(vertex string) bool {
		if len(path) == rule.distance+1 {
			return vertex == rule.target
		}
		for _, to := range next[rule.distance+1-len(path)][vertex] {
			if slices.Contains(path, any(to)) {
				continue
			}
			path = append(path, to)
			if find(to) {
				return true
			}
			path = path[:len(path)-1]
		}
		return false
	}
	if !find(rule.source) {
		return nil, errors.New("Reference path witness does not contain a valid shortest path")
	}
	return path, nil
}

func graphFixedResponse(request graphPoolRequest) (json.RawMessage, error) {
	var fields map[string]any
	if err := json.Unmarshal(request.Rule, &fields); err != nil {
		return nil, err
	}
	rule, ok := newTraceRule(fields)
	if !ok {
		return nil, errors.New("Invalid calibration projection")
	}
	var value []any
	switch rule.kind {
	case "vertex":
		if rule.absent {
			return json.RawMessage(`{"exception":"class org.apache.hugegraph.exception.NotFoundException","message":"Vertex does not exist"}`), nil
		}
		return jsJSON(map[string]any{"id": rule.id, "label": rule.label, "properties": struct{}{}})
	case "id-set":
		allowed := fields["allowed"].([]any)
		if rule.count > len(allowed) {
			return nil, errors.New("Insufficient reference IDs for calibration")
		}
		value = allowed[:rule.count]
	case "shortest-path":
		var err error
		value, err = calibrationPath(rule, fields["edges"].([]any))
		if err != nil {
			return nil, err
		}
	}
	if !rule.accepts(value) {
		return nil, errors.New("Invalid calibration witness")
	}
	var body any = value
	ptr := fields["pointer"].(string)
	if ptr != "" {
		parts := strings.Split(ptr[1:], "/")
		for i := len(parts) - 1; i >= 0; i-- {
			key := strings.ReplaceAll(strings.ReplaceAll(parts[i], "~1", "/"), "~0", "~")
			if idx, err := strconv.ParseUint(key, 10, 32); err == nil {
				if idx > 4096 {
					return nil, errors.New("Calibration array projection exceeds bound")
				}
				a := make([]any, idx+1)
				a[idx] = body
				body = a
			} else {
				body = map[string]any{key: body}
			}
		}
	}
	if request.Method == "POST" {
		obj, ok := body.(map[string]any)
		if !ok {
			return nil, errors.New("Invalid Gremlin calibration response")
		}
		obj["status"] = map[string]int{"code": 200}
	}
	return jsJSON(body)
}

func graphResponseSizes(raw json.RawMessage) (map[string]int, error) {
	var cases []graphPoolCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, err
	}
	sizes := map[string]int{}
	for _, c := range cases {
		if c.ID == "point" {
			continue
		}
		for _, item := range c.Pool {
			body, err := graphFixedResponse(item)
			if err != nil {
				return nil, err
			}
			sizes[c.ID] = max(sizes[c.ID], len(body))
		}
	}
	return sizes, nil
}

type fixedRoute struct {
	method               string
	status               int
	request              any
	identity, compressed []byte
}

func fixedResponse(method string, status int, request any, body []byte) (fixedRoute, error) {
	var zipped bytes.Buffer
	writer, err := gzip.NewWriterLevel(&zipped, 6)
	if err != nil {
		return fixedRoute{}, err
	}
	if _, err = writer.Write(body); err != nil {
		return fixedRoute{}, err
	}
	if err = writer.Close(); err != nil {
		return fixedRoute{}, err
	}
	return fixedRoute{method, status, request, body, zipped.Bytes()}, nil
}

func graphCalibrationRoutes(input string) (map[string]fixedRoute, error) {
	raw, err := configFile(input, 4<<20)
	if err != nil {
		return nil, err
	}
	var request struct{ Cases []graphPoolCase }
	if err = json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	routes := map[string]fixedRoute{}
	for _, c := range request.Cases {
		for i, item := range c.Pool {
			body, err := graphFixedResponse(item)
			if err != nil {
				return nil, err
			}
			route, err := fixedResponse(item.Method, item.Status, item.Body, body)
			if err != nil {
				return nil, err
			}
			routes[fmt.Sprintf("/graph/%s/%d", c.ID, i)] = route
		}
	}
	if len(routes) == 0 {
		return nil, errors.New("Missing graph calibration cases")
	}
	return routes, nil
}

// Canonical answer digests use sorted keys. The representative HTTP payloads
// retain the original field order so that the uncompressed bytes also agree.
func suiteResponse(item map[string]any) ([]byte, error) {
	answer, err := httpSuiteAnswer(item)
	if err != nil {
		return nil, err
	}
	data := answer.data
	switch item["oracle"] {
	case "rows", "map":
		var rows []viewObject
		if err = json.Unmarshal(data, &rows); err != nil {
			return nil, err
		}
		ordered := make([]json.RawMessage, len(rows))
		for i, row := range rows {
			fields := newGraphState()
			row.copyTo(fields, "id name value values active")
			ordered[i] = fields.wire()
		}
		data, err = jsJSON(ordered)
		if err != nil {
			return nil, err
		}
	}
	return []byte(`{"status":{"code":200},"result":{"data":` + string(data) + `}}`), nil
}

func httpCalibrationRoutes(ctx context.Context, dist, assets, source string) (map[string]fixedRoute, error) {
	suite, err := configSuite(dist)
	if err != nil {
		return nil, err
	}
	if err = os.Mkdir(assets, 0700); err != nil {
		return nil, err
	}
	routes := map[string]fixedRoute{}
	entries := []any{}
	for i, question := range suite.Questions {
		var item map[string]any
		if err = json.Unmarshal(question, &item); err != nil {
			return nil, err
		}
		c := suite.Cases[i]
		c.Body, err = httpCaseBody(c.Body, source)
		if err != nil {
			return nil, err
		}
		request, err := jsJSON(c.Body)
		if err != nil {
			return nil, err
		}
		body, err := suiteResponse(item)
		if err != nil {
			return nil, err
		}
		route, err := fixedResponse("POST", c.Status, nil, body)
		if err != nil {
			return nil, err
		}
		routes[string(request)] = route
		variants := map[string]httpAttachment{}
		for encoding, content := range map[string][]byte{"identity": body, "gzip": route.compressed} {
			name := c.ID + "." + encoding + ".bin"
			if err = publishWorkflowBytes(ctx, filepath.Join(assets, name), content); err != nil {
				return nil, err
			}
			variants[encoding] = httpAttachment{name, fmt.Sprintf("%x", sha256.Sum256(content)), int64(len(content))}
		}
		entries = append(entries, map[string]any{"id": c.ID, "requestUtf8": string(request), "requestSha256": fmt.Sprintf("%x", sha256.Sum256(request)), "answerSha256": c.Checks[1].Digest, "variants": variants})
	}
	binding := map[string]string{"suiteId": suite.ID, "version": suite.Version, "bundleSha256": suite.SHA}
	if source != "" {
		binding["traversalSource"] = source
	}
	manifest, err := jsJSON(map[string]any{
		"schemaVersion": 1, "kind": "http-generator-calibration-assets",
		"suite":   binding,
		"entries": entries, "performanceAccepted": false,
	})
	if err != nil {
		return nil, err
	}
	_, err = publishHTTPReceipt(ctx, filepath.Join(assets, "assets.json"), manifest)
	return routes, err
}
