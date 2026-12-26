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
	"errors"
	"os"
)

type httpUpgrade struct {
	Profile json.RawMessage            `json:"profile"`
	Binary  json.RawMessage            `json:"binary"`
	Limits  map[string]json.RawMessage `json:"limits"`
	Output  string                     `json:"output"`
}
type httpUpgraded struct {
	File     string          `json:"file"`
	Profile  json.RawMessage `json:"profile"`
	Executed bool            `json:"executed"`
	Accepted bool            `json:"performanceAccepted"`
}
type httpUpgradeReply struct {
	Handled bool           `json:"handled"`
	Data    *httpUpgraded  `json:"data,omitempty"`
	File    *artifactFault `json:"file,omitempty"`
}

func upgradeHTTPProfile(contracts map[string]json.RawMessage, req httpUpgrade) httpUpgradeReply {
	var profile map[string]json.RawMessage
	if json.Unmarshal(req.Profile, &profile) != nil || profile == nil || req.Limits == nil || escapedSurrogate.Match(req.Profile) {
		return httpUpgradeReply{}
	}
	path, err := configAbs(req.Output)
	if err != nil {
		return httpUpgradeReply{}
	}
	delete(profile, "clockReference")
	profile["schemaVersion"] = json.RawMessage("2")
	executor := map[string]json.RawMessage{"engine": json.RawMessage(`"go-http-v1"`), "binary": req.Binary}
	for key, value := range req.Limits {
		executor[key] = value
	}
	if pending := executor["maxPendingBytes"]; pending == nil || string(pending) == "null" {
		executor["maxPendingBytes"] = json.RawMessage("1048576")
	}
	profile["executor"], err = jsJSON(executor)
	if err != nil {
		return httpUpgradeReply{}
	}
	raw, err := jsJSON(profile)
	if err != nil {
		return httpUpgradeReply{}
	}
	// Use the same schema order and defaults as existing SDK profiles.
	wire, err := normalizeConfig(contracts, "http-go-profile", raw)
	if err != nil {
		return httpUpgradeReply{}
	}
	if err := publishNewHTTPConfig(path, wire); err != nil {
		if errors.Is(err, os.ErrExist) {
			return httpUpgradeReply{Handled: true, File: artifactIO("open", path, err)}
		}
		// Filesystems without hard links can still support the original
		// exclusive file writer. No destination was published in this call.
		return httpUpgradeReply{}
	}
	return httpUpgradeReply{Handled: true, Data: &httpUpgraded{File: path, Profile: wire}}
}

func httpUpgradeProtocol(dist string) int {
	var req httpUpgrade
	if json.NewDecoder(os.Stdin).Decode(&req) != nil {
		return 6
	}
	reply := upgradeHTTPProfile(installedConfigContracts(dist), req)
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if enc.Encode(reply) != nil {
		return 6
	}
	return 0
}
