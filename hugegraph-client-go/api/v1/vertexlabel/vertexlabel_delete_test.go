/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

package vertexlabel_test

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	hugegraph "github.com/apache/hugegraph-toolchain/hugegraph-client-go"
)

func TestDeleteVertexLabelReturnsTaskID(t *testing.T) {
	for _, tc := range []struct {
		name, graphSpace, path string
	}{
		{"legacy", "", "/graphs/hugegraph/schema/vertexlabels/person"},
		{"graphspace", "analytics", "/graphspaces/analytics/graphs/hugegraph/schema/vertexlabels/person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.RequestURI != tc.path {
					t.Errorf("request = %s %s, want DELETE %s", r.Method, r.RequestURI, tc.path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				if _, err := io.WriteString(w, `{"task_id":791}`); err != nil {
					t.Errorf("write delete response: %v", err)
				}
			}))
			defer server.Close()

			addr := server.Listener.Addr().(*net.TCPAddr)
			client, err := hugegraph.NewCommonClient(hugegraph.Config{
				Host: addr.IP.String(), Port: addr.Port, GraphSpace: tc.graphSpace, Graph: "hugegraph",
			})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.VertexLabel.DeleteByName(client.VertexLabel.DeleteByName.WithName("person"))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted || resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("unexpected response: status = %d, headers = %v", resp.StatusCode, resp.Header)
			}
			if got := resp.DeleteByNames.TaskID; got != 791 {
				t.Errorf("DeleteByNames.TaskID = %d, want 791", got)
			}
		})
	}
}
