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
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var err error
	failure := 6
	switch {
	case len(args) == 3 && args[0] == "__paired-bundle":
		err = pairedBundleCommand(args[1], args[2], os.Stdout)
	case len(args) == 1 && args[0] == "__paired-html":
		err = pairedPageCommand(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__paired-analysis":
		err = pairedAnalysisCommand(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__command-grammar":
		err = buildCommandGrammar(os.Stdout)
	// Workflows use exactly the same wait/cancel implementation as the CLI.
	// A declined read returns to its caller without entering the command parser.
	case len(args) >= 3 && args[0] == "__experiment-control":
		if code, handled := experimentControl(args[2:], args[1], false, true); handled {
			return code
		}
		fmt.Println(`{"handled":false}`)
		return 0
	case len(args) >= 3 && args[0] == "__task-control":
		if args[2] == "follow" {
			if code, handled := followTaskCommand(args[1], args[3:]); handled {
				return code
			}
		} else {
			if code, handled := readTaskCommand(append([]string{"task"}, args[2:]...), args[1], false); handled {
				return code
			}
		}
		fmt.Println(`{"handled":false}`)
		return 0
	case len(args) == 2 && (args[0] == "__freeze" || args[0] == "__verify"):
		err = taskProtocol(args[0], args[1])
	case len(args) == 2 && (args[0] == "__guard" || args[0] == "__fixture-guard" || args[0] == "__capability-probe" || args[0] == "__capture-component" || args[0] == "__loader-guard"):
		err = guard(args[1], args[0])
	case len(args) == 1 && args[0] == "__calibration-provider":
		err = superviseCalibrationProvider(os.Stdin, os.Stdout)
		if errors.Is(err, io.EOF) {
			return 1
		}
	case len(args) == 1 && args[0] == "__throughput-attempt":
		return startThroughputAttempt(os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__http-snapshot":
		err = writeHTTPSnapshot(args[1], os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__sf100-recover":
		err = recoverSF100(os.Stdin, os.Stdout)
	case (len(args) == 3 || len(args) == 4) && args[0] == "__import-lock":
		return importLockCommand(args[1:])
	case len(args) == 2 && args[0] == "__checkpoint-publish":
		return publishCheckpoint(args[1], os.Stdin)
	case len(args) == 2 && args[0] == "__http-seal":
		err = sealHTTPWorkflow(args[1], os.Stdin, os.Stdout)
		if errors.Is(err, io.EOF) {
			return 1
		}
	case len(args) == 1 && args[0] == "__http-measurement":
		err = measurementProtocol(os.Stdin, os.Stdout)
		if errors.Is(err, io.EOF) {
			return 1
		}
	case len(args) == 2 && args[0] == "__http-analysis":
		return rawHTTPAnalysisCommand(args[1], os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__http-raw-inventory":
		return rawHTTPInventoryCommand(args[1])
	case len(args) == 2 && args[0] == "__http-summary":
		err = json.NewEncoder(os.Stdout).Encode(readHTTPSummary(args[1]))
	case len(args) > 0 && args[0] == "__throughput-settings":
		err = writeSettings(args[1:], os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__throughput-budget":
		err = planBudget(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__profile-budget":
		err = planProfileBudget(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__comparison-bar":
		err = comparisonBar(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__comparison-publish":
		err = comparisonPublication(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__comparison-bundle":
		err = comparisonBundle(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__offline-report-sdk":
		return offlineReportSDK()
	case len(args) == 1 && args[0] == "__comparison-view":
		err = comparisonViewProtocol(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__comparison-curves":
		err = comparisonCurveProtocol(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__comparison-layout":
		err = comparisonLayout(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__throughput-analysis":
		err = analyzeThroughputPoints(os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__graph-import-shard":
		err = graphImportShardProtocol(args[1])
	case len(args) == 2 && args[0] == "__loader-attempt":
		err = loaderAttemptProtocol(args[1])
	case len(args) == 3 && args[0] == "__loader-prepare-attempt":
		return prepareLoaderAttemptCommand(args[1], args[2])
	case len(args) == 1 && args[0] == "__loader-installation":
		err = loaderInstallation(os.Stdin, os.Stdout)
	case (len(args) == 2 || len(args) == 3) && args[0] == "__loader-context":
		return loaderContextCommand(args[1:], true, os.Stdout)
	case len(args) == 1 && args[0] == "__loader-launch":
		err = loaderLaunchProtocol(os.Stdin, os.Stdout)
	case (len(args) == 2 || len(args) == 3) && args[0] == "__loader-inspect":
		return loaderContextCommand(args[1:], false, os.Stdout)
	case len(args) == 1 && (args[0] == "__calibration-cache" || args[0] == "__calibration-record"):
		err = calibrationProtocol(os.Stdin, os.Stdout, args[0] == "__calibration-record")
		if errors.Is(err, io.EOF) {
			return 1
		}
	case len(args) == 1 && args[0] == "__graph-import-binding":
		err = graphBindingSchedule(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__graph-schema":
		err = graphSchemaSchedule(os.Stdin, os.Stdout)
		if errors.Is(err, io.EOF) {
			return 1
		}
	case len(args) == 2 && args[0] == "__graph-import-source":
		return graphImportSourceCommand(args[1])
	case (len(args) == 3 || len(args) == 4) && args[0] == "__loader-jobs":
		expected := ""
		if len(args) == 4 {
			expected = args[3]
		}
		return loaderJobsSDK(args[1], args[2], expected)
	case len(args) == 1 && args[0] == "__loader-plan-shards":
		err = bindLoaderShards(os.Stdin, os.Stdout)
	case len(args) == 1 && (args[0] == "__protocol-read" || args[0] == "__protocol-checkpoint"):
		err = protocolAdapter(os.Stdin, os.Stdout, args[0] == "__protocol-checkpoint")
	case len(args) == 1 && args[0] == "__protocol-artifacts":
		err = verifyProtocolInputs(os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__loader-ack":
		return loaderAttemptAcknowledgement(args[1], os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__loader-ack":
		err = loaderAcknowledgement(os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__graph-import-prefix":
		return verifyImportPrefix(args[1], os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__import-coverage":
		err = importCoveragePlan(os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__fixture-schedule":
		err = fixtureSchedule(os.Stdin, os.Stdout)
	case len(args) == 1 && (args[0] == "__schedule" || args[0] == "__import-schedule" || args[0] == "__graph-project-schedule"):
		switch args[0] {
		case "__graph-project-schedule":
			err = graphProjectSchedule(os.Stdin, os.Stdout)
		case "__import-schedule":
			err = runImportSchedule(os.Stdin, os.Stdout)
		default:
			err = runSchedule(os.Stdin, os.Stdout)
		}
		// The parent closes the exchange when a workload adapter fails. Its
		// original diagnostic is authoritative; EOF adds no second failure.
		if errors.Is(err, io.EOF) {
			return 1
		}
		failure = 1
	default:
		var path string
		path, err = os.Executable()
		if err == nil {
			path, err = filepath.EvalSymlinks(path)
		}
		if err == nil {
			return installedCommand(args, filepath.Dir(filepath.Dir(filepath.Dir(path))))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return failure
	}
	return 0
}

func installedCommand(args []string, dist string) int {
	var err error
	switch {
	case len(args) > 1 && args[0] == "__gate-replay":
		return gateWorkerCommand(dist, args[1:])
	case len(args) > 1 && args[0] == "__capacity-verifier":
		return capacityWorkerCommand(dist, args[1:])
	case len(args) >= 4 && len(args) <= 6 && args[0] == "__calibration-serve":
		var source, bundle string
		if len(args) >= 5 {
			source = args[4]
		}
		if len(args) == 6 {
			bundle = args[5]
		}
		err = runCalibrationServer(dist, args[1], args[2], args[3], source, bundle)
	case (len(args) == 3 || len(args) == 4) && args[0] == "__http-workflow":
		var node string
		if len(args) == 4 {
			node = args[3]
		}
		err = runHTTPWorkflow(dist, args[1], args[2], node)
	case len(args) == 1 && args[0] == "__throughput-plan":
		err := planThroughput(dist, os.Stdin, os.Stdout)
		if err == nil {
			return 0
		}
		if !errors.Is(err, io.EOF) {
			fmt.Fprintln(os.Stderr, err)
		}
		return 1
	case len(args) == 1 && args[0] == "__graph-prepare":
		var req graphPrepareRequest
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return commandError("INTERNAL_ERROR", err.Error(), 6)
		}
		data, err := prepareGraphConfig(dist, installedConfigContracts(dist), req)
		code, _ := configCommandResult("graph.prepare", data, []any{}, err, false, true)
		return code
	case len(args) == 1 && args[0] == "__graph-query-cases":
		return graphCasesCommand()
	case len(args) == 2 && args[0] == "__graph-probe-receipt":
		err = graphProbeReceiptProtocol(args[1], os.Stdin, os.Stdout)
	case len(args) == 2 && args[0] == "__graph-query-profile":
		return graphQueryProfileCommand(dist, args[1])
	case len(args) == 1 && args[0] == "__throughput-progress":
		err = throughputProgressProtocol(dist, os.Stdin, os.Stdout)
	case len(args) == 1 && args[0] == "__throughput-stage":
		return throughputStageCommand(dist)
	case len(args) == 1 && args[0] == "__http-upgrade":
		return httpUpgradeProtocol(dist)
	case len(args) == 1 && args[0] == "__http-prepare":
		return prepareHTTPProtocol(dist)
	case len(args) >= 3 && args[0] == "__http-config":
		contracts := installedConfigContracts(dist)
		action := args[1]
		dry := action == "generate-dry"
		if dry {
			action = "generate"
		}
		code, _ := configCommand(dist, contracts, action, args[2:], dry, false, true)
		return code
	case len(args) == 1 && args[0] == "__http-suite":
		code, _ := httpSuiteCommand(dist, "", false, false, true)
		return code
	case (len(args) == 2 || len(args) == 3) && args[0] == "__benchmark-spec":
		id := ""
		if len(args) == 3 {
			id = args[2]
		}
		return specificationCommand(dist, args[1], id, args[1], false, false)
	case (len(args) == 1 || len(args) == 2) && args[0] == "__benchmark-catalog":
		if len(args) == 2 {
			return benchmarkCatalogCommand(filepath.Dir(dist), &args[1], false)
		}
		return benchmarkCatalogCommand(filepath.Dir(dist), nil, false)
	case len(args) == 1 && args[0] == "__graph-project-input":
		var req graphProjectRequest
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return commandError("INTERNAL_ERROR", err.Error(), 6)
		}
		inputs, err := readGraphProjectInputs(dist, installedConfigContracts(dist), req)
		code, _ := configCommandResult("graph.benchmark", inputs, nil, err, false, true)
		return code
	case len(args) == 1 && args[0] == "__throughput-sdk":
		return throughputSDKCommand(dist)
	case len(args) == 1 && args[0] == "__throughput-live":
		return throughputLiveCommand(dist)
	case len(args) == 1 && args[0] == "__http-comparison-task":
		return comparisonTaskSDKCommand()
	case len(args) == 1 && args[0] == "__http-preset-project":
		return presetProjectSDK(dist)
	case len(args) == 1 && args[0] == "__http-preset-report":
		return presetReportSDK(dist)
	case len(args) == 1 && args[0] == "__http-preset-plan":
		return presetPlanSDK(dist)
	case len(args) == 1 && args[0] == "__http-preset-verify":
		return presetVerifySDK(dist)
	case len(args) == 1 && args[0] == "__throughput-report-sdk":
		return throughputReportSDK(dist)
	case len(args) == 1 && args[0] == "__throughput-report-input":
		if err := throughputReportInputSDK(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case len(args) == 1 && args[0] == "__freeze-fixture-plan":
		return freezeFixtureSDK()
	case len(args) == 1 && args[0] == "__verify-fixture-plan":
		return verifyFixtureSDK()
	case len(args) == 1 && args[0] == "__resolve-fixture-component":
		return fixtureComponentSDK()
	case len(args) == 1 && args[0] == "__fixture-capability":
		return fixtureCapabilitySDK(dist)
	case len(args) == 2 && args[0] == "__graph-status":
		return graphStatusCommand(dist, args[1], false, true)
	case len(args) == 1 && args[0] == "__sf100-study-plan":
		return sf100PlanSDK(dist)
	case len(args) == 1 && args[0] == "__http-generator":
		return generatorSDK(dist)
	case len(args) == 1 && args[0] == "__http-confirmation-workflow":
		return confirmationWorkflowSDK(dist)
	case len(args) == 1 && args[0] == "__http-confirmation-lock":
		return confirmationLockSDK()
	case len(args) == 1 && args[0] == "__http-confirmation-inventory":
		return confirmationReportInventorySDK()
	case len(args) == 1 && args[0] == "__http-confirmation-points":
		return confirmationPointsSDK(dist)
	case len(args) == 1 && args[0] == "__http-confirmation-selection":
		return confirmationSelectionSDK()
	case len(args) == 1 && args[0] == "__http-capacity-verify":
		return capacityVerifySDK(dist)
	case len(args) == 1 && args[0] == "__http-capacity-plan":
		return capacityPlanSDK(dist)
	case len(args) == 1 && args[0] == "__http-capacity-inventory":
		return capacityInventorySDK()
	case len(args) == 1 && args[0] == "__http-preset-inventory":
		return presetInventorySDK()
	case len(args) == 1 && args[0] == "__http-preset-catalog":
		return httpPresetCatalogSDK(dist)
	case len(args) == 1 && args[0] == "__http-comparison-sdk":
		return comparisonSDKCommand(dist)
	case len(args) == 1 && args[0] == "__http-environment-sdk":
		return environmentSDKCommand(dist)
	case len(args) == 1 && (args[0] == "__http-runtime-sdk" || args[0] == "__http-component"):
		return httpComponentCommand(dist)
	case len(args) == 1 && args[0] == "__graph-import-sdk":
		return graphBoundImportCommand()
	case len(args) == 1 && args[0] == "__graph-project-sdk":
		return graphProjectSDKCommand(dist)
	case len(args) == 1 && args[0] == "__graph-project-worker":
		return graphProjectWorkerCommand(dist)
	case len(args) == 1 && args[0] == "__graph-project-import":
		return graphProjectImport(dist)
	case len(args) == 2 && args[0] == "__submit-window":
		return windowedTaskProtocol(dist, args[1])
	case len(args) == 1 && args[0] == "__http-profile":
		return httpProfileProtocol(dist)
	case len(args) >= 4 && args[0] == "__graph-dataset":
		ms, e := strconv.ParseInt(args[1], 10, 64)
		if e != nil || ms < 0 || ms > 2147483647 {
			return commandError("INTERNAL_ERROR", "Invalid preparation timeout", 6)
		}
		pyArgs := append([]string{filepath.Join(filepath.Dir(dist), "tools/graph-dataset.py")}, args[3:]...)
		return graphPython("graph.dataset.prepare", args[2], pyArgs, time.Duration(ms)*time.Millisecond, 8<<20, false)
	case len(args) == 1 && args[0] == "__controller-identity":
		var files []controllerFile
		files, err = controllerFiles(context.Background(), dist)
		if err == nil {
			err = json.NewEncoder(os.Stdout).Encode(files)
		}
	case (len(args) == 3 || len(args) == 4) && args[0] == "__experiment-submit":
		err = experimentSubmitProtocol(args[1], dist, args[2:])
	case (len(args) == 3 || len(args) == 4) && args[0] == "__submit":
		err = submitProtocol(args[1], dist, args[2], args[3:])
	case len(args) == 3 && (args[0] == "__fixture-worker" || args[0] == "__worker" && (runtime.GOOS == "linux" || runtime.GOOS == "darwin")):
		err = workExperiment(args[1], args[2], dist)
	case len(args) == 4 && args[0] == "__task-worker":
		err = workTask(dist, args[1], args[2], args[3])
	default:
		return command(args, dist)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 6
	}
	return 0
}
