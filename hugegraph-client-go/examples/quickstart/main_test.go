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

func TestRunQuickstart(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/versions":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"versions":{"version":"1.7.0","core":"1.7.0","gremlin":"3.5.1","api":"0.71"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/graphs/hugegraph/schema":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"propertykeys":[],"vertexlabels":[],"edgelabels":[],"indexlabels":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/gremlin":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"requestId":"req-1","status":{"message":"","code":200,"attributes":{}},"result":{"data":[],"meta":{}}}`))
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

	err = runQuickstart(hugegraph.Config{
		Host:  host,
		Port:  port,
		Graph: "hugegraph",
	})
	if err != nil {
		t.Fatalf("runQuickstart failed: %v", err)
	}
}
