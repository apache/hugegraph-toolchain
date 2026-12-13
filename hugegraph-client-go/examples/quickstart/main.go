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
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"

	hugegraph "github.com/apache/hugegraph-toolchain/hugegraph-client-go"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/hgtransport"
)

func configFromEnv() (hugegraph.Config, error) {
	host := envOrDefault("HUGEGRAPH_HOST", "127.0.0.1")
	portStr := envOrDefault("HUGEGRAPH_PORT", "8080")
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return hugegraph.Config{}, fmt.Errorf("invalid HUGEGRAPH_PORT %q: %w", portStr, err)
	}

	return hugegraph.Config{
		Host:       host,
		Port:       port,
		GraphSpace: os.Getenv("HUGEGRAPH_GRAPHSPACE"),
		Graph:      envOrDefault("HUGEGRAPH_GRAPH", "hugegraph"),
		Username:   envOrDefault("HUGEGRAPH_USER", "admin"),
		Password:   envOrDefault("HUGEGRAPH_PASSWORD", "pa"),
		Logger: &hgtransport.TextLogger{
			Output:             os.Stdout,
			EnableRequestBody:  false,
			EnableResponseBody: false,
		},
	}, nil
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func runQuickstart(cfg hugegraph.Config) error {
	client, err := hugegraph.NewCommonClient(cfg)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	versionResp, err := client.Version()
	if err != nil {
		return fmt.Errorf("query version: %w", err)
	}
	if versionResp.Body != nil {
		defer versionResp.Body.Close()
	}
	if versionResp.StatusCode != http.StatusOK {
		return fmt.Errorf("version returned unexpected status %d", versionResp.StatusCode)
	}
	fmt.Printf("HugeGraph version: %s (core=%s, api=%s, gremlin=%s)\n",
		versionResp.Versions.Version,
		versionResp.Versions.Core,
		versionResp.Versions.API,
		versionResp.Versions.Gremlin,
	)

	schemaResp, err := client.Schema()
	if err != nil {
		return fmt.Errorf("query schema: %w", err)
	}
	if schemaResp.Body != nil {
		defer schemaResp.Body.Close()
	}
	if schemaResp.StatusCode != http.StatusOK {
		return fmt.Errorf("schema returned unexpected status %d", schemaResp.StatusCode)
	}
	fmt.Printf("Schema counts: propertykeys=%d vertexlabels=%d edgelabels=%d indexlabels=%d\n",
		len(schemaResp.Data.Propertykeys),
		len(schemaResp.Data.Vertexlabels),
		len(schemaResp.Data.Edgelabels),
		len(schemaResp.Data.Indexlabels),
	)

	gremlinResp, err := client.Gremlin.Post(
		client.Gremlin.Post.WithGremlin("g.V().limit(5)"),
	)
	if err != nil {
		return fmt.Errorf("execute gremlin: %w", err)
	}
	if gremlinResp.Body != nil {
		defer gremlinResp.Body.Close()
	}
	if gremlinResp.StatusCode != http.StatusOK {
		return fmt.Errorf("gremlin returned status %d: %s", gremlinResp.StatusCode, gremlinResp.Data.Message)
	}
	fmt.Printf("Gremlin result: %+v\n", gremlinResp.Data.Result.Data)

	return nil
}

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	if err := runQuickstart(cfg); err != nil {
		log.Fatal(err)
	}
}
