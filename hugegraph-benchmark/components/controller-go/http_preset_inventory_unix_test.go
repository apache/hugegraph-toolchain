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
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPresetInventoryWireOrderAndFileType(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"\ue000", "\U00010000", "a"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("abc"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := presetInventory(context.Background(), dir)
	if err != nil || len(rows) != 3 {
		t.Fatalf("inventory: %v, %v", rows, err)
	}
	for i, name := range []string{"a", "\U00010000", "\ue000"} {
		if rows[i] != (presetFile{name, 3, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}) {
			t.Fatal(rows[i])
		}
	}
	if err = os.Symlink("a", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	_, err = presetInventory(context.Background(), dir)
	var f *workflowFault
	if !errors.As(err, &f) || f.Code != "HTTP_PRESET_LOCK" {
		t.Fatalf("accepted symlink: %v", err)
	}
}
