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

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	hugegraph "github.com/apache/hugegraph-toolchain/hugegraph-client-go"
)

func TestRunSchemaExample(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphs/hugegraph/schema/propertykeys":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"property_key":{"id":1,"name":"name","data_type":"TEXT","cardinality":"SINGLE"},"task_id":0}`))
		case r.Method == http.MethodPost && r.URL.Path == "/graphs/hugegraph/schema/vertexlabels":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1,"name":"person","id_strategy":"PRIMARY_KEY","properties":["name"],"primary_keys":["name"],"enable_label_index":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/graphs/hugegraph/schema/edgelabels":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1,"name":"knows","source_label":"person","target_label":"person","frequency":"SINGLE","enable_label_index":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/graphs/hugegraph/schema/propertykeys":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"propertykeys":[{"id":1,"name":"name","data_type":"TEXT","cardinality":"SINGLE"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/graphs/hugegraph/schema/vertexlabels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"vertexlabels":[{"id":1,"name":"person","id_strategy":"PRIMARY_KEY","properties":["name"],"primary_keys":["name"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/graphs/hugegraph/schema/edgelabels":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"edgelabels":[{"id":1,"name":"knows","source_label":"person","target_label":"person","frequency":"SINGLE"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	defer server.Close()

	host, portStr, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}

	err = runSchemaExample(hugegraph.Config{
		Host:  host,
		Port:  port,
		Graph: "hugegraph",
	})
	if err != nil {
		t.Fatalf("runSchemaExample failed: %v", err)
	}
}
