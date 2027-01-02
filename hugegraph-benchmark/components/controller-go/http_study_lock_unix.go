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

//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
)

type frozenStudyLock struct {
	Body   []byte
	Digest string
}

func prepareStudyLock(ctx context.Context, root string, cap int64, confirmation bool) (frozenStudyLock, error) {
	kind := "http-capacity-plan-lock"
	if confirmation {
		kind = "http-capacity-confirmation-lock"
	}
	files, err := capacityInventory(ctx, root, cap)
	if err != nil {
		return frozenStudyLock{}, err
	}
	digest, err := capacityContentDigest(files)
	if err != nil {
		return frozenStudyLock{}, err
	}
	lock := orderedObjectJSON(map[string]any{"schemaVersion": 1, "kind": kind, "contentDigest": digest, "files": files}, "schemaVersion kind contentDigest files")
	body, err := prettyHTTPDocument(lock)
	if err != nil {
		return frozenStudyLock{}, err
	}
	used := int64(len(body))
	for _, f := range files {
		used += int64(f.Bytes)
	}
	if used > cap {
		if confirmation {
			return frozenStudyLock{}, confirmationFault("PLAN_BUDGET", nil)
		}
		return frozenStudyLock{}, capacityFault("PLAN_BUDGET", "Actual child copies and lock exceed maxPlanBytes", nil)
	}
	return frozenStudyLock{body, digest}, nil
}
func publishStudyLock(ctx context.Context, root string, cap int64, confirmation bool) (string, error) {
	lock, err := prepareStudyLock(ctx, root, cap, confirmation)
	if err != nil {
		return "", err
	}
	name := "capacity.lock.json"
	if confirmation {
		name = "confirmation.lock.json"
	}
	if err = writePresetBytes(filepath.Join(root, name), lock.Body); err != nil {
		return "", err
	}
	return lock.Digest, nil
}

func verifyStudyMembers(ctx context.Context, root, name string, lock capacityFileLock) (int64, bool, error) {
	files, err := capacityInventory(ctx, root, 256<<20)
	if err != nil {
		return 0, false, err
	}
	files = slices.DeleteFunc(files, func(f presetFile) bool { return f.Path == name })
	if !slices.Equal(files, lock.Files) {
		return 0, false, nil
	}
	sum, err := capacityContentDigest(files)
	if err != nil || sum != lock.ContentDigest {
		return 0, false, err
	}
	var size int64
	for _, f := range files {
		size += int64(f.Bytes)
	}
	return size, true, nil
}

func confirmationLockSDK() int {
	in := json.NewDecoder(os.Stdin)
	var r struct {
		Root         string
		MaxPlanBytes int64
		Lock         *capacityFileLock
	}
	if in.Decode(&r) != nil || !filepath.IsAbs(r.Root) || (r.Lock == nil && (r.MaxPlanBytes < 4096 || r.MaxPlanBytes > 256<<20)) {
		return commandError("INTERNAL_ERROR", "Invalid confirmation lock request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	const command = "http.capacity.confirmation.lock"
	if r.Lock == nil {
		digest, err := publishStudyLock(ctx, r.Root, r.MaxPlanBytes, true)
		if err != nil {
			return presetSDKResult(command, nil, err)
		}
		return output(command, digest, false)
	}
	size, ok, err := verifyStudyMembers(ctx, r.Root, "confirmation.lock.json", *r.Lock)
	if err != nil {
		return presetSDKResult(command, nil, err)
	}
	if !ok {
		return commandOutcome(confirmationFault("PLAN_CHANGED", nil))
	}
	return output(command, size, false)
}
