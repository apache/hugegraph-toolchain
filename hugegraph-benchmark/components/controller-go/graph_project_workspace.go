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
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The workload process owns the v1 PID marker and releases it when its
// controller disconnects. The scheduler reserves the directory and uses the
// marker's original inode and owner when publishing durable project state.
func (p *graphProjectPlan) open(w graphProjectSteps) error {
	if !filepath.IsAbs(p.Out) || len(p.Workspace.Config) == 0 {
		return fmt.Errorf("Invalid graph project workspace")
	}
	var existing *bool
	if err := os.MkdirAll(filepath.Dir(p.Out), 0700); err == nil {
		err = os.Mkdir(p.Out, 0700)
		present := errors.Is(err, os.ErrExist)
		if present && !p.Resume {
			return planFault("GRAPH_PROJECT_EXISTS", "Choose a new output or --resume the original project")
		}
		if err == nil || present {
			existing = &present
		}
	}
	// A failed mkdir leaves the existing SDK filesystem diagnostic available.
	var receipt struct {
		Existing *bool
		LeaseID  string
		OwnerPID int
	}
	if err := w.call(projectStep{Action: "workspace", Existing: existing}, &receipt); err != nil {
		return err
	}
	if receipt.Existing == nil || existing != nil && *existing != *receipt.Existing || receipt.LeaseID != "" && receipt.OwnerPID <= 0 {
		return fmt.Errorf("Invalid graph project workspace acknowledgement")
	}
	p.Existing, p.leaseID, p.ownerPID = *receipt.Existing, receipt.LeaseID, receipt.OwnerPID
	// Hash under the acquired workspace ownership, after the same reservation
	// point as older clients. Keep JSON field order for historical identities.
	sources := p.Workspace
	if p.sdkIdentity || strings.ContainsRune(sources.Profile, 0) || strings.ContainsRune(sources.Settings, 0) {
		// Preserve the original UTF-16 binding or the runtime-specific path diagnostic.
		return w.ask("workspace-identity", "", nil, &p.Identity)
	}
	profile, _, err := fileDigest(sources.Profile)
	var settings *string
	if err == nil && sources.Settings != "" {
		var sum string
		sum, _, err = fileDigest(sources.Settings)
		settings = &sum
	}
	if err != nil {
		var file *os.PathError
		if !errors.As(err, &file) {
			return err
		}
		path := file.Path
		if file.Op == "read" {
			path = ""
		} // Node stream read errors carry no pathname.
		if err := w.call(projectStep{Action: "workspace-file-error", Fault: artifactIO(file.Op, path, file.Err)}, &struct{}{}); err != nil {
			return err
		}
		return fmt.Errorf("Missing graph project file error")
	}
	p.Identity, err = jsJSON(struct {
		Config     json.RawMessage `json:"config"`
		Profile    string          `json:"profile"`
		Settings   *string         `json:"settings"`
		Dataset    string          `json:"dataset"`
		LoaderHome string          `json:"loaderHome"`
		Preset     string          `json:"preset"`
	}{sources.Config, profile, settings, p.Dataset, sources.LoaderHome, p.Preset})
	return err
}

func (p *graphProjectPlan) publish(name string, body json.RawMessage) error {
	if p.leaseID != "" {
		return writeLeasedImport(p.Out, p.leaseID, p.ownerPID, name, body)
	}
	return syncBytes(filepath.Join(p.Out, name), append(body, '\n'))
}

func (p *graphProjectPlan) checkLease() error {
	if p.leaseID == "" {
		return nil
	}
	return withImportLease(p.Out, p.leaseID, p.ownerPID, func() error { return nil })
}

func (p *graphProjectPlan) checkDataset(w graphProjectSteps) error {
	meta, ok := readGraphDatasetManifest(p.Dataset)
	var scale int
	if ok {
		scale = int(meta["scaleFactor"].(float64))
	} else {
		// Preserve the installed source schema's precise diagnostics on old or
		// noncanonical metadata before allowing the importer to act.
		var checked struct{ ScaleFactor int }
		if err := w.ask("dataset-metadata", "", nil, &checked); err != nil {
			return err
		}
		scale = checked.ScaleFactor
	}
	if scale != p.ScaleFactor {
		return planFault("GRAPH_SCALE", "Project scale differs from the prepared dataset")
	}
	return nil
}
