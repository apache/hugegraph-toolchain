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
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

func TestGraphPreparationReplyAccounting(t *testing.T) {
	const body = `{"vertices":[]}`
	for _, tc := range []struct {
		coding string
		encode func(io.Writer) io.WriteCloser
	}{
		{"identity", nil},
		{"br", func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) }},
		{"gzip", func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }},
		{"deflate", func(w io.Writer) io.WriteCloser { return zlib.NewWriter(w) }},
		{"deflate", func(w io.Writer) io.WriteCloser { z, _ := flate.NewWriter(w, 1); return z }},
	} {
		for _, n := range []int{len(body), graphReplyLimit, graphReplyLimit + 1} {
			raw := body + strings.Repeat(" ", n-len(body))
			var b bytes.Buffer
			if tc.encode != nil {
				d := tc.encode(&b)
				io.WriteString(d, raw)
				d.Close()
			} else {
				b.WriteString(raw)
			}
			r := &http.Response{Body: io.NopCloser(&b), Header: http.Header{"Content-Encoding": []string{tc.coding}}}
			v, err := graphReplyBody(context.Background(), r)
			if n > graphReplyLimit {
				if err == nil || err.Error() != "Preparation response exceeds 1 MiB" {
					t.Fatal(tc.coding, err)
				}
				continue
			}
			if err != nil || string(v) != raw {
				t.Fatal(tc.coding, n, err)
			}
		}
	}
}

func TestGraphPOSTPreservesIdentityAndNeverReplays(t *testing.T) {
	token := "Bearer synthetic-test-value"
	t.Setenv("HGBENCH_TEST_GRAPH_TOKEN", token)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if r.Method != "POST" || r.URL.Path != "/graphs/bench/schema/vertexlabels" || r.Header.Get("Authorization") != token || r.Header.Get("Content-Type") != "application/json" {
			t.Error("Unexpected method, URL or credentials")
		}
		var req struct{ Name string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Name != "person" {
			t.Error("Unexpected schema body")
		}
		switch n {
		case 1:
			w.WriteHeader(201)
			io.WriteString(w, `{"name":"person"}`)
		case 2:
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		case 3:
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(307)
		default:
			t.Error("Unexpected replay")
		}
	}))
	defer server.Close()
	roots := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	p := graphHTTPSettings{Origin: server.URL, GraphPath: "/graphs/bench", AuthorizationEnv: "HGBENCH_TEST_GRAPH_TOKEN", Roots: string(roots), UserAgent: "node"}
	c, err := p.client()
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	q := func() error {
		_, err := p.request(context.Background(), c, schemaRequest{"/schema/vertexlabels", map[string]any{"name": "person"}})
		return err
	}
	if err := q(); err != nil {
		t.Fatal(err)
	}
	if err := q(); err == nil || err.Error() != "TypeError: fetch failed" || requests.Load() != 2 {
		t.Fatal(err, requests.Load())
	}
	if err := q(); err == nil || err.Error() != "Preparation POST /schema/vertexlabels failed, HTTP 307; import stopped" || requests.Load() != 3 {
		t.Fatal(err, requests.Load())
	}
	t.Setenv("HGBENCH_TEST_GRAPH_TOKEN", "not bearer")
	if err := q(); err == nil || err.Error() != "Use an environment variable containing Bearer authorization" || requests.Load() != 3 {
		t.Fatal(err)
	}
}

func TestGraphRequestCancelsOpenResponse(t *testing.T) {
	waiting := make(chan struct{})
	closed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		close(waiting)
		<-r.Context().Done()
		close(closed)
	}))
	defer server.Close()
	p := graphHTTPSettings{Origin: server.URL, GraphPath: "/graphs/bench"}
	c, _ := p.client()
	defer c.CloseIdleConnections()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := p.request(ctx, c, schemaRequest{Path: "/schema"}); done <- err }()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("missing request")
	}
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("connection remained open")
	}
}

func TestGraphPreparationExtraCA(t *testing.T) {
	t.Setenv("HGBENCH_NODE", filepath.Join(t.TempDir(), "missing-node"))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "br")
		writer := brotli.NewWriter(w)
		defer writer.Close()
		io.WriteString(writer, `{"vertices":[]}`)
	}))
	defer server.Close()
	p := graphHTTPSettings{Origin: server.URL, GraphPath: "/graphs/bench"}
	ca := filepath.Join(t.TempDir(), "test.pem")
	t.Setenv("NODE_EXTRA_CA_CERTS", ca)
	if _, err := p.client(); err == nil {
		t.Fatal("missing CA accepted")
	}
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := p.client()
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	raw, err := p.request(context.Background(), client, schemaRequest{Path: "/graph/vertices?limit=1"})
	if err != nil || string(raw) != `{"vertices":[]}` {
		t.Fatal(err, string(raw))
	}
}
