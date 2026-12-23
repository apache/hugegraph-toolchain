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
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/edgelabel"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/propertykey"
	"github.com/apache/hugegraph-toolchain/hugegraph-client-go/api/v1/vertexlabel"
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
	}, nil
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func hasPropertyKey(client *hugegraph.CommonClient, name string) (bool, error) {
	resp, err := client.Propertykey.GetAll()
	if err != nil {
		return false, fmt.Errorf("list property keys: %w", err)
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list property keys returned status %d", resp.StatusCode)
	}
	for _, pk := range resp.Data.Propertykeys {
		if pk.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func hasVertexLabel(client *hugegraph.CommonClient, name string) (bool, error) {
	resp, err := client.VertexLabel.GetAll()
	if err != nil {
		return false, fmt.Errorf("list vertex labels: %w", err)
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list vertex labels returned status %d", resp.StatusCode)
	}
	for _, vl := range resp.Data.Vertexlabels {
		if vl.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func hasEdgeLabel(client *hugegraph.CommonClient, name string) (bool, error) {
	resp, err := client.EdgeLabel.GetAll()
	if err != nil {
		return false, fmt.Errorf("list edge labels: %w", err)
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("list edge labels returned status %d", resp.StatusCode)
	}
	for _, el := range resp.Data.Edgelabels {
		if el.Name == name {
			return true, nil
		}
	}
	return false, nil
}

func runSchemaExample(cfg hugegraph.Config) error {
	client, err := hugegraph.NewCommonClient(cfg)
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}

	pkExists, err := hasPropertyKey(client, "name")
	if err != nil {
		return err
	}
	if !pkExists {
		pkResp, err := client.Propertykey.Create(
			client.Propertykey.Create.WithReqData(propertykey.CreateRequestData{
				Name:        "name",
				DataType:    "TEXT",
				Cardinality: "SINGLE",
			}),
		)
		if err != nil {
			return fmt.Errorf("create property key: %w", err)
		}
		if pkResp.Body != nil {
			defer pkResp.Body.Close()
		}
		if pkResp.StatusCode != http.StatusAccepted && pkResp.StatusCode != http.StatusCreated && pkResp.StatusCode != http.StatusOK {
			return fmt.Errorf("create property key returned status %d", pkResp.StatusCode)
		}
	}

	vlExists, err := hasVertexLabel(client, "person")
	if err != nil {
		return err
	}
	if !vlExists {
		vlResp, err := client.VertexLabel.Create(
			client.VertexLabel.Create.WithReqData(vertexlabel.CreateRequestData{
				Name:             "person",
				IDStrategy:       "PRIMARY_KEY",
				Properties:       []string{"name"},
				PrimaryKeys:      []string{"name"},
				EnableLabelIndex: true,
			}),
		)
		if err != nil {
			return fmt.Errorf("create vertex label: %w", err)
		}
		if vlResp.Body != nil {
			defer vlResp.Body.Close()
		}
		if vlResp.StatusCode != http.StatusCreated && vlResp.StatusCode != http.StatusOK {
			return fmt.Errorf("create vertex label returned status %d", vlResp.StatusCode)
		}
	}

	elExists, err := hasEdgeLabel(client, "knows")
	if err != nil {
		return err
	}
	if !elExists {
		elResp, err := client.EdgeLabel.Create(
			client.EdgeLabel.Create.WithReqData(edgelabel.CreateRequestData{
				Name:             "knows",
				SourceLabel:      "person",
				TargetLabel:      "person",
				Frequency:        "SINGLE",
				Properties:       nil,
				EnableLabelIndex: true,
			}),
		)
		if err != nil {
			return fmt.Errorf("create edge label: %w", err)
		}
		if elResp.Body != nil {
			defer elResp.Body.Close()
		}
		if elResp.StatusCode != http.StatusCreated && elResp.StatusCode != http.StatusOK {
			return fmt.Errorf("create edge label returned status %d", elResp.StatusCode)
		}
	}

	pks, err := client.Propertykey.GetAll()
	if err != nil {
		return fmt.Errorf("list property keys: %w", err)
	}
	if pks.Body != nil {
		defer pks.Body.Close()
	}
	if pks.StatusCode != http.StatusOK {
		return fmt.Errorf("list property keys returned status %d", pks.StatusCode)
	}

	vls, err := client.VertexLabel.GetAll()
	if err != nil {
		return fmt.Errorf("list vertex labels: %w", err)
	}
	if vls.Body != nil {
		defer vls.Body.Close()
	}
	if vls.StatusCode != http.StatusOK {
		return fmt.Errorf("list vertex labels returned status %d", vls.StatusCode)
	}

	els, err := client.EdgeLabel.GetAll()
	if err != nil {
		return fmt.Errorf("list edge labels: %w", err)
	}
	if els.Body != nil {
		defer els.Body.Close()
	}
	if els.StatusCode != http.StatusOK {
		return fmt.Errorf("list edge labels returned status %d", els.StatusCode)
	}

	fmt.Printf("Verified schema: propertykeys=%d vertexlabels=%d edgelabels=%d\n",
		len(pks.Data.Propertykeys),
		len(vls.Data.Vertexlabels),
		len(els.Data.Edgelabels),
	)
	return nil
}

func main() {
	cfg, err := configFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	if err := runSchemaExample(cfg); err != nil {
		log.Fatal(err)
	}
}
