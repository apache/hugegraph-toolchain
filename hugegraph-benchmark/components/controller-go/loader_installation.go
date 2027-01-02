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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const loaderLogConfig = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
	"<Configuration status=\"WARN\"><Appenders><Console name=\"console\">" +
	"<PatternLayout pattern=\"%d %-5p %c - %m%n\"/></Console></Appenders><Loggers>" +
	"<Root level=\"INFO\"><AppenderRef ref=\"console\"/></Root></Loggers></Configuration>\n"

func shellLiteral(arg string) string { return "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'" }

func freezeLoaderFile(path string, text string, mode fs.FileMode) (controllerFile, *artifactFault) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if errors.Is(err, os.ErrExist) {
		changed := &artifactFault{Code: "GRAPH_LOADER_LOGGING", Message: "Generated Loader logging files changed; do not replay"}
		prior, e := os.Lstat(path)
		if e != nil {
			return controllerFile{}, artifactIO("lstat", path, e)
		}
		if !prior.Mode().IsRegular() || prior.Size() != int64(len(text)) || mode == 0700 && prior.Mode().Perm()&0111 == 0 {
			return controllerFile{}, changed
		}
		old, e := openEvidenceInput(path)
		if e != nil {
			return controllerFile{}, artifactIO("open", path, e)
		}
		defer old.Close()
		raw, e := io.ReadAll(io.LimitReader(old, int64(len(text))+1))
		if e != nil {
			return controllerFile{}, artifactIO("read", path, e)
		}
		if !bytes.Equal(raw, []byte(text)) {
			return controllerFile{}, changed
		}
	} else if err != nil {
		return controllerFile{}, artifactIO("open", path, err)
	} else {
		_, err = io.WriteString(f, text)
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err != nil {
			return controllerFile{}, artifactIO("write", path, err)
		}
		if closeErr != nil {
			return controllerFile{}, artifactIO("close", path, closeErr)
		}
	}
	sum := sha256.Sum256([]byte(text))
	return controllerFile{path, hex.EncodeToString(sum[:])}, nil
}

type loaderRuntime struct {
	Command      []string         `json:"command"`
	TrackedFiles []controllerFile `json:"trackedFiles"`
}

func inspectLoader(ctx context.Context, home, out, configURL string) (loaderRuntime, *artifactFault) {
	config, wrapper := filepath.Join(out, "loader-log4j2.xml"), filepath.Join(out, "loader-launcher.sh")
	launcher := filepath.Join(home, "bin", "hugegraph-loader.sh")
	script := "#!/bin/sh\nHGBENCH_LOG_CONFIG=" + shellLiteral(configURL) + "\nexport JVM_OPTS=\"${JVM_OPTS:-} -Dlog4j.configurationFile=$HGBENCH_LOG_CONFIG\"\nexec " + shellLiteral(launcher) + " \"$@\"\n"
	result := loaderRuntime{Command: []string{wrapper}}
	configFile, fault := freezeLoaderFile(config, loaderLogConfig, 0600)
	if fault != nil {
		return result, fault
	}
	wrapperFile, fault := freezeLoaderFile(wrapper, script, 0700)
	if fault != nil {
		return result, fault
	}
	for _, tree := range []string{"bin", "lib", "conf"} {
		if fault := result.inventory(ctx, filepath.Join(home, tree)); fault != nil {
			return result, fault
		}
	}
	result.TrackedFiles = append(result.TrackedFiles, configFile, wrapperFile)
	return result, nil
}

// ReadDir preserves the v1 name-sorted, depth-first inventory order.
func (result *loaderRuntime) inventory(ctx context.Context, dir string) *artifactFault {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return artifactIO("scandir", dir, err)
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return &artifactFault{Message: "Loader inventory cancelled"}
		}
		path := filepath.Join(dir, entry.Name())
		switch {
		case entry.Type()&os.ModeSymlink != 0:
			return &artifactFault{Code: "GRAPH_LOADER", Message: "Use a Loader installation without symlinks"}
		case entry.IsDir():
			if f := result.inventory(ctx, path); f != nil {
				return f
			}
		case entry.Type().IsRegular():
			if len(result.TrackedFiles) >= 5000 {
				return &artifactFault{Code: "GRAPH_LOADER", Message: "Loader installation has too many files"}
			}
			file, e := openEvidenceInput(path)
			if e != nil {
				return artifactIO("open", path, e)
			}
			h := sha256.New()
			_, e = io.Copy(h, cancellableFileReader{ctx, file})
			file.Close()
			if e != nil {
				return artifactIO("read", path, e)
			}
			result.TrackedFiles = append(result.TrackedFiles, controllerFile{path, hex.EncodeToString(h.Sum(nil))})
		}
	}
	return nil

}

type cancellableFileReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancellableFileReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func loaderInstallation(r io.Reader, w io.Writer) error {
	in := json.NewDecoder(r)
	var input struct{ Home, Out, ConfigURL string }
	if err := in.Decode(&input); err != nil {
		return err
	}
	if !filepath.IsAbs(input.Home) || !filepath.IsAbs(input.Out) {
		return fmt.Errorf("expected absolute Loader directories")
	}
	ctx, cancel := whileConnected(in)
	defer cancel()
	runtime, fault := inspectLoader(ctx, input.Home, input.Out, input.ConfigURL)
	return json.NewEncoder(w).Encode(map[string]any{"action": "done", "result": map[string]any{"data": runtime, "fault": fault}})
}
