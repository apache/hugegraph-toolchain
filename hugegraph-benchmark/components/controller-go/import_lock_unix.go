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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type importOwner struct {
	PID      int    `json:"pid"`
	Hostname string `json:"hostname"`
}

func importMarkerID(info os.FileInfo) string {
	stat := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d-%d-%d", stat.Dev, stat.Ino, info.ModTime().UnixNano())
}

// Lease reclamation and checkpoint replacement share the directory lock so
// a disconnected worker cannot publish progress into its successor's state.
func writeLeasedImport(dir, token string, pid int, name string, body json.RawMessage) error {
	return withImportLease(dir, token, pid, func() error { return syncBytes(filepath.Join(dir, name), append(body, '\n')) })
}

func withImportLease(dir, token string, pid int, publish func() error) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_SH); err != nil {
		return err
	}
	marker := filepath.Join(dir, ".import.lock")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || importMarkerID(info) != token {
		return planFault("GRAPH_IMPORT_LOCK", "Import lock ownership changed; inspect state.json")
	}
	var owner importOwner
	raw, err := os.ReadFile(marker)
	host, hostErr := os.Hostname()
	if err != nil || hostErr != nil || json.Unmarshal(raw, &owner) != nil || pid <= 0 || owner.PID != pid || owner.Hostname != host {
		return planFault("GRAPH_IMPORT_LOCK", "Import lock ownership changed; inspect state.json")
	}
	return publish()
}

type importLockReply struct {
	Handled bool   `json:"handled"`
	ID      string `json:"id,omitempty"`
}

func importLockCommand(args []string) int {
	action, directory := args[0], args[1]
	acquire := action == "acquire" && len(args) == 2
	token := ""
	if !acquire {
		if action != "release" || len(args) != 3 {
			return usageError("CLI_USAGE", "Invalid import lock action")
		}
		token = args[2]
	}
	lease, err := changeImportLock(directory, os.Getppid(), acquire, token)
	if err != nil {
		return loaderPlanError(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(lease); err != nil {
		return loaderPlanError(err)
	}
	return 0
}

func changeImportLock(directory string, pid int, acquire bool, token string) (importLockReply, error) {
	dir, err := os.Open(directory)
	if err != nil {
		return importLockReply{}, err
	}
	defer dir.Close()
	// Serialize the short read/reclaim/publish transaction on the stable
	// directory inode. The v1 PID marker remains visible throughout the import.
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		if acquire && (errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS)) {
			return importLockReply{}, nil
		}
		return importLockReply{}, err
	}
	host, err := os.Hostname()
	if err != nil {
		return importLockReply{}, err
	}
	owner := importOwner{pid, host}
	path := filepath.Join(directory, ".import.lock")
	raw, err := os.ReadFile(path)
	if err == nil {
		var old importOwner
		if json.Unmarshal(raw, &old) != nil || old.PID <= 0 {
			if acquire {
				// Let the v1 reader surface its original malformed-marker diagnostic.
				return importLockReply{}, nil
			}
			return importLockReply{}, planFault("GRAPH_IMPORT_LOCK", "Import lock ownership changed; inspect state.json")
		}
		if old.Hostname != host {
			return importLockReply{}, planFault("GRAPH_IMPORT_LOCK", "Import lock belongs to another host")
		}
		if acquire {
			if !errors.Is(syscall.Kill(old.PID, 0), syscall.ESRCH) {
				return importLockReply{}, planFault("GRAPH_IMPORT_LOCK", "The original importer is still running; inspect state.json")
			}
		} else {
			info, e := os.Lstat(path)
			if e != nil {
				return importLockReply{}, e
			}
			if old != owner || importMarkerID(info) != token {
				return importLockReply{}, planFault("GRAPH_IMPORT_LOCK", "Import lock ownership changed; inspect state.json")
			}
		}
		if err := os.Remove(path); err != nil {
			return importLockReply{}, err
		}
	} else if !acquire || !errors.Is(err, os.ErrNotExist) {
		return importLockReply{}, err
	}
	if !acquire {
		return importLockReply{Handled: true}, nil
	}
	// Publish a complete v1 marker for existing readers and older importers.
	body, err := json.Marshal(owner)
	if err != nil {
		return importLockReply{}, err
	}
	tmp, err := writeSyncedTemp(directory, bytes.NewReader(body))
	if err != nil {
		return importLockReply{}, err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return importLockReply{}, planFault("GRAPH_IMPORT_LOCK", "The original importer is still running; inspect state.json")
		}
		return importLockReply{}, err
	}
	info, err := os.Lstat(tmp)
	if err != nil {
		return importLockReply{}, err
	}
	return importLockReply{Handled: true, ID: importMarkerID(info)}, nil
}
