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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

const loaderLogLimit = 64 << 20

type loaderEvidence struct {
	Path   string `json:"path"`
	Bytes  string `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type loaderAckInput struct {
	Directory                                 string
	Category, Records, ShardID, RequestDigest string
	Target                                    json.RawMessage
	MaxLogBytes                               int64
	Evidence, Artifacts                       []loaderEvidence
}
type loaderAck struct {
	SchemaVersion   int              `json:"schemaVersion"`
	Kind            string           `json:"kind"`
	RequestDigest   string           `json:"requestDigest"`
	Target          json.RawMessage  `json:"target"`
	ShardID         string           `json:"shardId"`
	Records         string           `json:"records"`
	Effect          string           `json:"effect"`
	ContentVerified bool             `json:"contentVerified"`
	DatasetVerified bool             `json:"datasetVerified"`
	WriteReplayed   bool             `json:"writeReplayed"`
	NextAction      string           `json:"nextAction"`
	Evidence        []loaderEvidence `json:"evidence"`
}

// Hash the exact stdout bytes inspected by the counter parser. stderr only
// needs a streaming digest. Both observations bind the descriptor to the
// file captured before reading either stream.
func loaderLog(path string, info os.FileInfo, stdout bool, remaining int64, wanted loaderEvidence) ([]byte, error) {
	if info.Size() > remaining {
		return nil, fmt.Errorf("Combined Loader log budget exceeded")
	}
	file, err := openEvidenceInput(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameAckFile(info, opened) {
		return nil, fmt.Errorf("Loader evidence changed")
	}
	digest := sha256.New()
	bounded := io.LimitReader(file, info.Size()+1)
	var body []byte
	var n int64
	if stdout {
		body, err = io.ReadAll(io.TeeReader(bounded, digest))
		n = int64(len(body))
	} else {
		n, err = io.Copy(digest, bounded)
	}
	if err != nil {
		return nil, err
	}
	if n != info.Size() {
		return nil, fmt.Errorf("Loader evidence changed")
	}
	if strconv.FormatInt(n, 10) != wanted.Bytes || hex.EncodeToString(digest.Sum(nil)) != wanted.SHA256 {
		return nil, fmt.Errorf("Loader log digest differs")
	}
	return body, nil
}

func acknowledgeLoader(p loaderAckInput) (loaderAck, error) {
	if p.MaxLogBytes < 1 || p.MaxLogBytes > loaderLogLimit {
		return loaderAck{}, fmt.Errorf("Invalid Loader log budget")
	}
	if len(p.Artifacts) != 2 {
		return loaderAck{}, fmt.Errorf("Unexpected Loader logs")
	}
	before := make([]os.FileInfo, 0, 2)
	seen := make(map[string]bool, 2)
	for _, f := range p.Artifacts {
		if (f.Path != "stdout.log" && f.Path != "stderr.log") || seen[f.Path] {
			return loaderAck{}, fmt.Errorf("Unexpected Loader logs")
		}
		seen[f.Path] = true
	}
	for _, f := range p.Artifacts {
		info, err := ackFile(filepath.Join(p.Directory, f.Path), loaderLogLimit)
		if err != nil {
			return loaderAck{}, err
		}
		before = append(before, info)
	}
	var stdout []byte
	remaining := p.MaxLogBytes
	for i, f := range p.Artifacts {
		output := f.Path == "stdout.log"
		body, err := loaderLog(filepath.Join(p.Directory, f.Path), before[i], output, remaining, f)
		if err != nil {
			return loaderAck{}, err
		}
		if output {
			stdout = body
		}
		n, _ := strconv.ParseInt(f.Bytes, 10, 64) // loaderLog matched the actual byte count.
		remaining -= n
	}
	if msg := checkLoaderSummary(stdout, p.Category, p.Records); msg != "" {
		return loaderAck{}, fmt.Errorf("%s", msg)
	}
	for i, f := range p.Artifacts {
		if err := checkAckFile(filepath.Join(p.Directory, f.Path), before[i]); err != nil {
			return loaderAck{}, err
		}
	}
	return loaderAck{
		SchemaVersion: 1, Kind: "sf100-write-acknowledgement", RequestDigest: p.RequestDigest, Target: p.Target,
		ShardID: p.ShardID, Records: p.Records, Effect: "acknowledged-writes",
		NextAction: "full-content-verification-before-dataset-acceptance", Evidence: append(p.Evidence, p.Artifacts...),
	}, nil
}

func loaderAcknowledgement(r io.Reader, w io.Writer) error {
	var p loaderAckInput
	if err := json.NewDecoder(r).Decode(&p); err != nil {
		return err
	}
	ack, err := acknowledgeLoader(p)
	if err != nil {
		return json.NewEncoder(w).Encode(map[string]string{"issue": err.Error()})
	}
	return json.NewEncoder(w).Encode(ack)
}
