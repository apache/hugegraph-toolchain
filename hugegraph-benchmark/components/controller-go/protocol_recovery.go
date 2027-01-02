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
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
)

type wireObservation struct {
	Version        int                `json:"protocolVersion"`
	Kind           string             `json:"kind"`
	RequestDigest  string             `json:"requestDigest"`
	Target         wireTarget         `json:"target"`
	ShardID        string             `json:"shardId"`
	Disposition    string             `json:"disposition"`
	Records        *string            `json:"records"`
	Scope          string             `json:"scope"`
	WriterQuiesced bool               `json:"writerQuiesced"`
	Evidence       []protocolArtifact `json:"evidence"`
}

func (o *wireObservation) hasSchema() bool {
	if o.Version != 1 || o.Kind != "sf100-load-observation" || !digestPattern.MatchString(o.RequestDigest) ||
		!o.Target.valid() || !taskName.MatchString(o.ShardID) || !slices.Contains([]string{"committed", "absent", "partial", "unknown"}, o.Disposition) ||
		(o.Records != nil && !protocolCount.MatchString(*o.Records)) || o.Scope != "entire-shard-identities-and-content" ||
		len(o.Evidence) < 1 || len(o.Evidence) > 16 {
		return false
	}
	for _, a := range o.Evidence {
		if !validProtocolArtifact(a) {
			return false
		}
	}
	return true
}

func (e *protocolExchange) readObservation(path string) (*wireObservation, error) {
	var o wireObservation
	if _, err := readProtocol(path, &o); err != nil {
		return nil, err
	}
	if !o.hasSchema() {
		return nil, errProtocolCompatibility
	}
	if err := checkArtifactPaths(o.Evidence); err != nil {
		return nil, err
	}
	if o.Disposition != "unknown" && !o.WriterQuiesced {
		return nil, errors.New("A decisive observation requires quiesced writers throughout the scan")
	}
	if o.RequestDigest != e.Digest || o.Target != *e.Request.Target || o.ShardID != e.Request.Shard.ID {
		return nil, errors.New("Observation belongs to another request, target epoch or shard")
	}
	count := e.Request.Shard.Records
	switch o.Disposition {
	case "committed":
		if o.Records == nil || *o.Records != count {
			return nil, errors.New("Committed observation requires the complete shard count")
		}
	case "absent":
		if o.Records == nil || *o.Records != "0" {
			return nil, errors.New("Absent observation must prove zero records")
		}
	case "partial":
		// Both decimal counts have already passed the canonical v1 count grammar.
		if o.Records == nil || len(*o.Records) > len(count) || len(*o.Records) == len(count) && *o.Records > count {
			return nil, errors.New("Invalid partial-shard count")
		}
	}
	return &o, nil
}
func (e *protocolExchange) recover(ctx context.Context, root, observation string) (recoveryResult, error) {
	input := recoveryInput{RequestDigest: e.Digest, Stage: e.Request.Stage, Completed: e.Receipt != nil && e.Receipt.Status == "completed"}
	if observation != "" && input.Stage != "load" {
		return recoveryResult{}, errors.New("Only load recovery accepts a reconciliation observation")
	}
	// Later, explicit observations supersede the receipt's original commit proof.
	proofFromReceipt := input.Stage == "load" && observation == "" && input.Completed && root != ""
	if proofFromReceipt || input.Stage == "convert" && input.Completed && root != "" {
		if err := verifyExchangeFiles(ctx, root, e.Artifacts); err != nil {
			return recoveryResult{}, err
		}
		if proofFromReceipt {
			observation = filepath.Join(root, findNamed(e.Receipt.Artifacts, "commit-proof").Path)
		} else {
			input.VerifiedOutput = true
		}
	}
	if observation != "" {
		o, err := e.readObservation(observation)
		if err != nil {
			return recoveryResult{}, err
		}
		if proofFromReceipt && o.Disposition != "committed" {
			return recoveryResult{}, errors.New("Commit receipt contains a non-committed proof")
		}
		if root != "" {
			if err := verifyExchangeFiles(ctx, root, o.Evidence); err != nil {
				return recoveryResult{}, err
			}
			input.Disposition = &o.Disposition
		}
	}
	return decideRecovery(input)
}

type protocolFiles struct{ Request, Receipt, ArtifactRoot, Observation string }

func (files protocolFiles) evaluate(ctx context.Context, mode string) (any, error) {
	e, err := readExchange(files.Request, files.Receipt)
	if err != nil {
		return nil, err
	}
	switch mode {
	case "exchange":
		return e.inspect(ctx, files.ArtifactRoot)
	case "recover":
		return e.recover(ctx, files.ArtifactRoot, files.Observation)
	}
	return nil, errors.New("unknown protocol operation")
}
func protocolCommand(a componentAction, pretty bool) (int, bool) {
	var mode string
	switch a.Path {
	case "benchmark exchange":
		mode = "exchange"
	case "benchmark recover":
		mode = "recover"
	case "benchmark checkpoint":
		mode = "checkpoint"
	default:
		return 0, false
	}
	opts := a.optionValues()
	receipt, _ := opts["receipt"].(string)
	root, _ := opts["artifactRoot"].(string)
	observation, _ := opts["observation"].(string)
	files := protocolFiles{a.Args[0].(string), receipt, root, observation}
	var result any
	var err error
	if mode == "checkpoint" {
		result, err = files.checkpoint(context.Background(), a.Root)
	} else {
		result, err = files.evaluate(context.Background(), mode)
	}
	if errors.Is(err, errProtocolCompatibility) {
		return 0, false
	}
	if err != nil {
		fault := protocolFault(err)
		return commandError(fault.Code, fault.Message, fault.ExitCode), true
	}
	return output("benchmark."+mode, result, pretty), true
}

func protocolFault(err error) *workflowFault {
	var fault *workflowFault
	if errors.As(err, &fault) {
		return fault
	}
	var problem *configProblem
	if errors.As(err, &problem) {
		return commandFault(problem)
	}
	return &workflowFault{Code: "SF100_PROTOCOL_INVALID", Message: err.Error(), ExitCode: 2}
}

// A library caller keeps stdin open during potentially large artifact reads.
func protocolAdapter(r io.Reader, w io.Writer, checkpoint bool) error {
	dec := json.NewDecoder(r)
	var p struct {
		protocolFiles
		Mode, Root string
	}
	if err := dec.Decode(&p); err != nil {
		return err
	}
	ctx, cancel := whileConnected(dec)
	defer cancel()
	var data any
	var err error
	if checkpoint {
		data, err = p.checkpoint(ctx, p.Root)
	} else {
		data, err = p.evaluate(ctx, p.Mode)
	}
	var reply any
	switch {
	case errors.Is(err, errProtocolCompatibility):
		reply = map[string]any{"action": "done", "result": nil}
	case err != nil:
		fault := protocolFault(err)
		reply = map[string]any{"action": "error", "code": fault.Code, "message": fault.Message, "exitCode": fault.ExitCode}
	default:
		reply = map[string]any{"action": "done", "result": data}
	}
	return json.NewEncoder(w).Encode(reply)
}
