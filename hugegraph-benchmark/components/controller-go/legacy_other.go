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

//go:build !unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"time"
)

func runHTTPWorkflow(dist, plan, layout, node string) error {
	return fmt.Errorf("MVP execution requires Linux or macOS")
}

func gateWorkerCommand(string, []string) int     { return 3 }
func capacityWorkerCommand(string, []string) int { return 3 }

func runCalibrationServer(dist, track, dir, wall, source, bundle string) error {
	return fmt.Errorf("MVP execution requires Linux or macOS")
}

func isolateProvider(*exec.Cmd) {}

func measurementSignal(*os.ProcessState) string { return "null" }

func legacy(script string, args []string) int {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	cmd := exec.Command(node, append([]string{script}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}

func guard(path, mode string) error { return fmt.Errorf("native process groups require Unix") }

func workTask(dist, root, id, token string) error {
	return fmt.Errorf("component tasks require Linux or macOS")
}

func schemaDiagnostic(string, json.RawMessage, map[string]json.RawMessage, ...string) error {
	return errProtocolCompatibility
}
func taskPlanCommand(filename, out string, dry, pretty bool, contracts map[string]json.RawMessage) (int, bool) {
	return 0, false
}

func followThroughputChild(context.Context, string, string, time.Time, bool, <-chan struct{}) (string, error) {
	return "", nil
}

func followTaskCommand(root string, args []string) (int, bool) { return 0, false }

func taskLookupFailure(componentAction) (int, bool) { return 0, false }

func readTaskCommand(words []string, root string, pretty bool) (int, bool) { return 0, false }

func taskProtocol(action, base string) error { fmt.Println(`{"handled":false}`); return nil }

func runTaskCommand(words []string, root, dist string, pretty bool) (int, bool) { return 0, false }
func submitProtocol(root, dist, key string, sizeArg []string) error {
	fmt.Println(`{"handled":false}`)
	return nil
}

func experimentControl(words []string, root string, pretty bool, sdk bool) (int, bool) {
	return 0, false
}

func experimentSubmitProtocol(root, dist string, args []string) error {
	fmt.Println(`{"handled":false}`)
	return nil
}
func experimentSubmitCommand(call *componentCall, dist, version string, pretty bool) (int, bool) {
	return 0, false
}

func experimentResultCommand(call *componentCall, pretty bool) (int, bool) { return 0, false }

func experimentPlanCommand(call *componentCall, dist, version string, pretty bool) (int, bool) {
	if call.Path == "doctor" {
		return commandError("UNSUPPORTED_PLATFORM", "MVP execution requires Linux or macOS", 3), true
	}
	return 0, false
}

func workExperiment(root, id, dist string) error { return fmt.Errorf("fixture workers require Unix") }

func httpExecutionCommand(a componentAction, dist string, contracts map[string]json.RawMessage, pretty bool) (int, bool) {
	return 0, false
}

func windowedTaskProtocol(dist, root string) int {
	return commandError("UNSUPPORTED_PLATFORM", "Component tasks require Linux or macOS", 3)
}
func httpProfileProtocol(dist string) int {
	return commandError("UNSUPPORTED_PLATFORM", "Component tasks require Linux or macOS", 3)
}

func inspectHTTPBinary(ctx context.Context, file string) (*httpBinaryInspection, error) {
	return nil, errProtocolCompatibility
}
func registerHTTPPlan(ctx context.Context, root, file string, profile *graphState) (*httpRegistration, error) {
	return nil, errProtocolCompatibility
}
func freezeHTTPSnapshot(ctx context.Context, task json.RawMessage, base string) (json.RawMessage, error) {
	return nil, nil
}

func standaloneGraphImport(map[string]any) bool { return false }
func runGraphImportCommand(context.Context, componentAction, string, json.RawMessage, graphImportSource, string, importPreview, bool) int {
	return loaderContextCompatibility
}

func importLockCommand(args []string) int { fmt.Println(`{"handled":false}`); return 0 }

func graphProjectWorkerCommand(string) int {
	return commandError("UNSUPPORTED_PLATFORM", "Native graph project worker requires POSIX", 3)
}

func workflowCommand(a componentAction, dist string, pretty bool, inputs *graphProjectInputs) (int, bool) {
	return 0, false
}

func openEvidenceInput(path string) (*os.File, error) { return os.Open(path) }

func withImportLease(dir, token string, pid int, publish func() error) error {
	return errProtocolCompatibility
}

func writeLeasedImport(dir, token string, pid int, name string, body json.RawMessage) error {
	return errProtocolCompatibility
}

func graphImportShardProtocol(string) error { fmt.Println(`{"compatibility":"job"}`); return nil }

func loaderAttemptProtocol(out string) error {
	return fmt.Errorf("Loader supervision requires POSIX process groups")
}

func executeLoaderCommand(_ *checkedLoaderJob, _ string, _ bool) (int, bool) {
	return commandError("UNSUPPORTED_PLATFORM", "Loader supervision requires POSIX process groups", 3), true
}

func prepareLoaderAttemptCommand(file, out string) int { return loaderContextCompatibility }

func (p *throughputProgress) submitMeasurement(entry throughputStageEntry, budget *throughputLimits) (stageAcknowledgement, error) {
	return stageAcknowledgement{}, errProtocolCompatibility
}
func (p *throughputProgress) stopOwnedTask(context.Context) error { return nil }

func submitWindowedTask(context.Context, string, string, json.RawMessage, int64, time.Time, bool) (json.RawMessage, error) {
	return nil, &workflowFault{Code: "UNSUPPORTED_PLATFORM", Message: "Component tasks require Linux or macOS", ExitCode: 3}
}

func nativeOfflineReport(context.Context, string, string, []string) ([]byte, error) {
	return nil, errProtocolCompatibility
}

func nativeArchiveReport(context.Context, string, archiveReportRequest) (json.RawMessage, error) {
	return nil, errProtocolCompatibility
}

func stockControllerRuntime() (string, bool) { return "", false }

func throughputLiveCommand(string) int { return 3 }

func (w *projectWorker) perform(context.Context, projectStep) (any, error) {
	return nil, errProtocolCompatibility
}
func (w *projectWorker) release() error { return nil }

func graphBoundImportCommand() int { fmt.Println(`{"$result":{"handled":false}}`); return 0 }

func httpRuntimeCommand(componentAction, string, map[string]json.RawMessage, bool) (int, bool) {
	return 0, false
}

func httpComponentCommand(string) int { return 3 }

func httpEnvironmentCommand(componentAction, string, map[string]json.RawMessage, bool) (int, bool) {
	return 0, false
}
func environmentSDKCommand(string) int { return 3 }

func groupedHTTPCommand(componentAction, string, map[string]json.RawMessage, bool) (int, bool) {
	return 0, false
}

func comparisonCommand(componentAction, string, bool) (int, bool) { return 0, false }
func comparisonSDKCommand(string) int                             { return 3 }

func comparisonTaskSDKCommand() int { return 3 }

func httpPresetCommand(componentAction, string, map[string]json.RawMessage, bool) (int, bool) {
	return 0, false
}
func httpPresetCatalogSDK(string) int { return 3 }

func presetInventorySDK() int { return 3 }

func presetVerifySDK(string) int { return 3 }

func presetProjectSDK(string) int { return 3 }

func presetPlanSDK(string) int { return 3 }

func presetReportSDK(string) int { return 3 }

func capacityInventorySDK() int { return 3 }

func capacityVerifySDK(string) int { return 3 }

func capacityPlanSDK(string) int { return 3 }

func confirmationPointsSDK(string) int { return 3 }

func confirmationReportInventorySDK() int { return 3 }

func confirmationLockSDK() int { return 3 }

func confirmationWorkflowSDK(string) int { return 3 }

func generatorSDK(string) int { return 3 }

func nativeFixtureDocument(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errProtocolCompatibility
}

func fixtureComponentSDK() int {
	return output("components.resolve", map[string]bool{"compatibility": true}, false)
}
func fixtureCapabilitySDK(string) int { return 3 }

// Windows uses the registered scientific reader for its platform-specific file checks.
func clockEvidenceFiles(context.Context, string, map[string]any) error { return nil }

func engineToolCommand(componentAction, string, bool) (int, bool) { return 0, false }

func clockVerification(context.Context, string, map[string]any) (json.RawMessage, error) {
	return nil, errProtocolCompatibility
}
