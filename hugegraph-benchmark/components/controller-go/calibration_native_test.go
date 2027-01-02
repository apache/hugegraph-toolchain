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

//go:build unix

package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProviderRequestAndCompression(t *testing.T) {
	route, err := fixedResponse("POST", 200, nil, []byte("verified"))
	if err != nil {
		t.Fatal(err)
	}
	p := providerLoop{track: "http", routes: map[string]fixedRoute{"request": route}, errors: map[string]int{}}
	for _, test := range []struct {
		path, body, encoding string
		status               int
	}{
		{"/gremlin", "request", "gzip", 200},
		{"/gremlin", "request", "identity", 200},
		{"/gremlin", "request", "br", 400},
		{"/gremlin", "wrong", "gzip", 400},
		{"/gremlin?x", "request", "gzip", 400},
	} {
		r := httptest.NewRequest("POST", test.path, strings.NewReader(test.body))
		r.Header.Set("Accept-Encoding", test.encoding)
		w := httptest.NewRecorder()
		p.respond(w, r)
		if w.Code != test.status {
			t.Fatalf("%+v: %d", test, w.Code)
		}
		if w.Code != 200 {
			continue
		}
		var body io.Reader = w.Body
		if test.encoding == "gzip" {
			gz, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer gz.Close()
			body = gz
		}
		if raw, err := io.ReadAll(body); err != nil || string(raw) != "verified" {
			t.Fatalf("response %s: %v", raw, err)
		}
	}
	if p.requests != 2 || p.errors["requestErrors"] != 3 {
		t.Fatalf("requests %d errors %v", p.requests, p.errors)
	}
}

func TestCalibrationWitnessOrder(t *testing.T) {
	r := graphPoolRequest{Method: "POST", Rule: json.RawMessage(`{"kind":"shortest-path","pointer":"/result/data/0","source":"a","target":"d","distance":3,"edges":[["a","b"],["b","a"],["b","c"],["c","d"],["a","x"],["x","c"]]}`)}
	body, err := graphFixedResponse(r)
	if err != nil || string(body) != `{"result":{"data":[["a","b","c","d"]]},"status":{"code":200}}` {
		t.Fatalf("%s %v", body, err)
	}
	r.Rule = json.RawMessage(strings.Replace(string(r.Rule), `"c","d"`, `"c","a"`, 1))
	if _, err := graphFixedResponse(r); err == nil {
		t.Fatal("missing path accepted")
	}
}

func TestNativeProtocolDigest(t *testing.T) {
	raw := json.RawMessage(`{"goVersion":"go","goos":"darwin","goarch":"arm64","_":{"11":2,"2":-0,"01":3,"A":4,"a":5},"a-b":{},"a_b":true}`)
	expected, err := valueDigest(json.RawMessage(`{"_":{"2":0,"11":2,"01":3,"a":5,"A":4},"a_b":true,"a-b":{},"goarch":"arm64","goos":"darwin","goVersion":"go"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := sourceValueDigest(raw, nil)
	if err != nil || got != expected {
		t.Fatalf("digest: %s, %v, want %s", got, err, expected)
	}
}
