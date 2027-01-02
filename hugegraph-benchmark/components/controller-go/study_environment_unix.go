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
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

var (
	studyCommit      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	studyID          = regexp.MustCompile(`^[0-9a-f]{32}$`)
	studyImage       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	studyNodeVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+`)
)

const studyLabel = "org.apache.hugegraph.hgbench.http"

type sharedStudy struct {
	build, settings, environment evidenceObject
	files                        map[string]presetFile
	sources                      evidenceRoot
}
type environmentStudy struct {
	plan, ready, final                     evidenceObject
	planSHA, attempt, container, invariant string
	pre, post                              modeEvidence
}

func buildInventory(v any) (map[string]presetFile, error) {
	list := asList(v)
	if len(list) == 0 || len(list) > 100000 {
		return nil, evIssue("BUILD_INVENTORY")
	}
	files := map[string]presetFile{}
	for _, entry := range list {
		f := asObject(entry)
		if jsTruthy(f["type"]) && f["type"] != "file" {
			continue
		}
		name := asText(f["path"])
		if _, exists := files[name]; exists || !evInt(f["bytes"], 0) || !evSHA(f["sha256"]) {
			return nil, evIssue("BUILD_INVENTORY")
		}
		if !evValidName(name) {
			return nil, evIssue("EVIDENCE_PATH")
		}
		files[name] = presetFile{name, int(evidenceNumber(f, "bytes")), asText(f["sha256"])}
	}
	return files, nil
}
func (s *sharedStudy) validate(execution evidenceObject) error {
	b, e, c := s.build, s.environment, s.settings
	if _, ok := b["testsRun"].(bool); !ok || !matchesString(studyCommit, b["sourceCommit"]) || !strings.HasPrefix(asText(b["distribution"]), "/") {
		return evIssue("SHARED_BUILD_CONTRACT")
	}
	var err error
	s.files, err = buildInventory(b["files"])
	if err != nil {
		return err
	}
	if !evidenceFields(c, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-environment-settings", "distribution": b["distribution"]}) || evHas(c, "mode") {
		return evIssue("SHARED_SETTINGS_CONTRACT")
	}
	if !evidenceFields(e, evidenceObject{"schemaVersion": 1.0, "kind": "http-comparison-host-environment", "hostBootId": execution["hostBootId"]}) ||
		!matchesString(uuidBoot, e["hostBootId"]) || !evStrings(asObject(e["kernel"]), "release architecture") || !evStrings(asObject(e["cpu"]), "model") ||
		!evInt(evAt(e, "cpu.logicalProcessors"), 1) || !evInt(e["memoryBytes"], 1) || !evStrings(asObject(e["docker"]), "serverVersion") ||
		!matchesString(studyImage, c["image"]) || evAt(e, "docker.imageId") != c["image"] || !matchesString(studyNodeVersion, evAt(e, "node.version")) || asList(e["coRunningJobs"]) == nil {
		return evIssue("SHARED_ENVIRONMENT_CONTRACT")
	}
	return nil
}
func dockerIsolation(info, b evidenceObject) bool {
	h := asObject(info["HostConfig"])
	for _, p := range asObject(evAt(info, "NetworkSettings.Ports")) {
		if jsTruthy(p) {
			return false
		}
	}
	return len(asObject(h["PortBindings"])) == 0 && !jsTruthy(h["PublishAllPorts"]) &&
		evidenceFields(h, evidenceObject{"ReadonlyRootfs": true, "Memory": b["memoryBytes"], "MemorySwap": b["memoryBytes"], "NanoCpus": math.Round(evidenceNumber(b, "cpus") * 1e9), "PidsLimit": b["pids"]}) &&
		evSame(h["CapDrop"], []string{"ALL"}) && len(asList(h["CapAdd"])) == 0 && !jsTruthy(h["Privileged"]) && slices.Contains(asList(h["SecurityOpt"]), any("no-new-privileges:true")) &&
		evAt(h, "RestartPolicy.Name") == "no" && !jsTruthy(h["PidMode"]) && len(asList(h["Devices"])) == 0 && len(asList(h["VolumesFrom"])) == 0 && evAt(h, "LogConfig.Type") == "none"
}
func dockerBinds(info evidenceObject, expect evidenceObject) bool {
	mounts := asList(info["Mounts"])
	if mounts == nil {
		return false
	}
	binds := evidenceObject{}
	for _, item := range mounts {
		m := asObject(item)
		dest := asText(m["Destination"])
		if m["Type"] == "tmpfs" && dest == "/tmp" {
			continue
		}
		if m["Type"] != "bind" || evHas(binds, dest) {
			return false
		}
		binds[dest] = []any{m["Source"], m["RW"]}
	}
	return evSame(binds, expect)
}
func (s *environmentStudy) targetContainer(info evidenceObject) error {
	plan := s.plan
	settings := asObject(plan["settings"])
	b, c, h := asObject(settings["budget"]), asObject(info["Config"]), asObject(info["HostConfig"])
	if !evSHA(info["Id"]) || !evidenceFields(info, evidenceObject{"Name": "/" + asText(plan["containerName"]), "Image": settings["image"]}) ||
		!evidenceFields(asObject(c["Labels"]), evidenceObject{studyLabel + ".attempt": s.attempt, studyLabel + ".plan": s.planSHA}) {
		return evIssue("CONTAINER_IDENTITY")
	}
	if !(evNumber(plan, "owner.uid") > 0) || c["User"] != evString(evAt(plan, "owner.uid"))+":"+evString(evAt(plan, "owner.gid")) || h["NetworkMode"] != "none" || !dockerIsolation(info, b) {
		return evIssue("CONTAINER_RESOURCE_ISOLATION")
	}
	if !evSame(c["Entrypoint"], []any{settings["python"]}) || !evSame(c["Cmd"], []string{"-B", "/control/hugegraph-service.py", "--plan", "/control/plan.json", "--plan-sha256", s.planSHA, "--work", "/work"}) || c["WorkingDir"] != "/work" {
		return evIssue("CONTAINER_COMMAND")
	}
	if !evSame(h["Tmpfs"], evidenceObject{"/tmp": "rw,exec,nosuid,nodev,size=" + evString(b["tmpfsBytes"]) + ",mode=1777"}) {
		return evIssue("CONTAINER_TMPFS")
	}
	if !dockerBinds(info, evidenceObject{"/opt/hugegraph": []any{settings["distribution"], false}, "/opt/jdk": []any{settings["javaHome"], false}, "/control": []any{plan["root"], false}, "/work": []any{asText(plan["root"]) + "/work", true}, "/work/scripts": []any{asText(settings["distribution"]) + "/scripts", false}}) {
		return evIssue("CONTAINER_MOUNTS")
	}
	return nil
}

func studyProperties(text string) (map[string]string, error) {
	props := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "!") {
			continue
		}
		k, v, found := strings.Cut(line, "=")
		if _, dup := props[k]; !found || k == "" || dup {
			return nil, evIssue("ENVIRONMENT_PROPERTIES")
		}
		props[k] = v
	}
	return props, nil
}

func (s *environmentStudy) configuration(dir evidenceRoot, shared sharedStudy, mode string) error {
	plan := s.plan
	settings := maps.Clone(asObject(plan["settings"]))
	delete(settings, "mode")
	if !reflect.DeepEqual(settings, shared.settings) {
		return evIssue("ENVIRONMENT_SETTINGS_DIFFER")
	}
	sources := asObject(plan["sources"])
	if !reflect.DeepEqual(evAt(sources, "distribution.path"), shared.build["distribution"]) || !reflect.DeepEqual(evAt(sources, "javaHome.path"), settings["javaHome"]) {
		return evIssue("ENVIRONMENT_SOURCE_PATH")
	}
	files, err := buildInventory(evAt(sources, "distribution.files"))
	if err != nil {
		return err
	}
	if !maps.Equal(files, shared.files) {
		return evIssue("ENVIRONMENT_BUILD_DIFFER")
	}
	controls := []string{"hugegraph-environment.py", "hugegraph-service.py", "hugegraph-mode-probe.py", "jvm-clock-capture.py", "conf/gremlin-server.yaml", "conf/rest-server.properties", "conf/graphs/hugegraph.properties", "conf/log4j2.xml", "conf/java-security.properties"}
	if jsTruthy(settings["jvmObservation"]) {
		controls = append(controls, "jvm-observation.py", "jvm-observation/spec.json", "jvm-observation/plan.json", "jvm-observation/plan.lock.json")
	}
	entries := asList(plan["controlFiles"])
	if len(entries) != len(controls) {
		return evIssue("ENVIRONMENT_CONTROL_INVENTORY")
	}
	conf := map[string]string{}
	for _, name := range controls {
		f := evFind(entries, "path", name)
		if f == nil {
			return evIssue("ENVIRONMENT_CONTROL_INVENTORY")
		}
		content, err := dir.bytes(name, 8<<20)
		if err != nil {
			return err
		}
		if !evFileMatches(f, content) {
			return evIssue("ENVIRONMENT_CONTROL_DIGEST")
		}
		if strings.HasSuffix(name, ".py") {
			current, err := shared.sources.bytes(name, 8<<20)
			if err != nil {
				return err
			}
			if f["sha256"] != evidenceSHA(current) {
				return evIssue("ENVIRONMENT_IMPLEMENTATION_DIFFER")
			}
		} else {
			conf[name] = string(content)
		}
	}
	server := asObject(settings["server"])
	const restPath = "conf/rest-server.properties"
	props, err := studyProperties(conf[restPath])
	if err != nil {
		return err
	}
	rest := map[string]string{
		"graphs": "/control/conf/graphs", "restserver.url": "http://127.0.0.1:18080", "gremlinserver.url": "http://127.0.0.1:18182", "gremlinserver.rest_execution_mode": mode,
		"restserver.max_worker_threads": evString(server["httpWorkerThreads"]), "gremlinserver.max_route": evString(server["maxRoute"]),
		"gremlinserver.timeout": evString(server["timeoutSeconds"]), "restserver.request_timeout": evString(server["timeoutSeconds"]),
		"restserver.connection_idle_timeout": evString(server["idleTimeoutSeconds"]), "restserver.connection_max_requests": evString(server["connectionMaxRequests"]),
		"memory_monitor.threshold": "1", "log.slow_query_body_limit": "0",
	}
	if !maps.Equal(props, rest) {
		return evIssue("ENVIRONMENT_SETTINGS_CONFIG_DIFFER")
	}
	graph, err := studyProperties(conf["conf/graphs/hugegraph.properties"])
	if err != nil {
		return err
	}
	if !maps.Equal(graph, map[string]string{"gremlin.graph": "org.apache.hugegraph.HugeFactory", "backend": "rocksdb", "serializer": "binary", "store": "hugegraph", "rocksdb.data_path": "/work/data", "rocksdb.wal_path": "/work/data", "vertex.cache_capacity": "1000", "edge.cache_capacity": "1000"}) {
		return evIssue("ENVIRONMENT_GRAPH_CONFIG")
	}
	lines := strings.Split(strings.ReplaceAll(conf["conf/gremlin-server.yaml"], "\r\n", "\n"), "\n")
	for k, v := range (evidenceObject{"host": "127.0.0.1", "port": 18182, "gremlinPool": server["gremlinPool"], "threadPoolBoss": server["bossThreads"], "threadPoolWorker": server["workerThreads"], "maxWorkQueueSize": server["maxWorkQueueSize"], "evaluationTimeout": evidenceNumber(server, "timeoutSeconds") * 1000, "maxContentLength": server["maxContentLengthBytes"], "resultIterationBatchSize": server["resultIterationBatchSize"]}) {
		count := 0
		for _, line := range lines {
			if strings.HasPrefix(line, k+":") {
				count++
				if line != k+": "+evString(v) {
					return evIssue("ENVIRONMENT_SETTINGS_CONFIG_DIFFER")
				}
			}
		}
		if count != 1 {
			return evIssue("ENVIRONMENT_SETTINGS_CONFIG_DIFFER")
		}
	}
	const security = "conf/java-security.properties"
	if plan["endpoint"] != "http://127.0.0.1:18080/gremlin" || evFileSHA(entries, security) != files[security].SHA256 {
		return evIssue("ENVIRONMENT_SECURITY_CONFIG")
	}
	const modeKey = "gremlinserver.rest_execution_mode="
	conf[restPath] = strings.Replace(conf[restPath], modeKey+mode, modeKey+"__arm__", 1)
	s.invariant = evHash(evidenceObject{"sources": sources, "conf": conf, "settings": settings, "owner": plan["owner"], "classpath": plan["classpath"], "initClasspath": plan["initClasspath"]})
	return nil
}

func (s *environmentStudy) formal(dir evidenceRoot, boot string) error {
	contract := s.plan["formalControlsContract"]
	if !jsTruthy(contract) {
		return nil
	}
	if contract != "hg-monitor-off-host-swap-off-v1" {
		return evIssue("FORMAL_CONTROLS_CONTRACT")
	}
	c, err := dir.object("formal-controls.json")
	if err != nil {
		return err
	}
	if !evidenceFields(c, evidenceObject{"schemaVersion": 1.0, "kind": "http-formal-environment-controls", "contract": contract, "attemptId": s.attempt, "planSha256": s.planSHA, "allPassed": true, "maximumSwapTotalBytes": 0.0, "maximumActiveSwapAreas": 0.0}) || !evInt(c["checks"], 2) {
		return evIssue("FORMAL_CONTROLS_FAILED")
	}
	for _, key := range []string{"first", "last"} {
		if !evidenceFields(asObject(c[key]), evidenceObject{"passed": true, "swapTotalBytes": 0.0, "activeSwapAreas": 0.0, "memoryMonitorDisabled": true, "memoryMonitorThreshold": 1.0, "hostBootId": boot}) {
			return evIssue("FORMAL_CONTROLS_SAMPLE")
		}
	}
	first, err := evNs(evAt(c, "first.atMonotonicNs"))
	if err != nil {
		return err
	}
	last, err := evNs(evAt(c, "last.atMonotonicNs"))
	if err != nil {
		return err
	}
	if last.Cmp(first) < 0 {
		return evIssue("FORMAL_CONTROLS_ORDER")
	}
	return nil
}

func (s *environmentStudy) lifecycle(dir evidenceRoot, mode string) error {
	ready, err := dir.object("work/ready.json")
	if err != nil {
		return err
	}
	service, err := dir.object("work/service-result.json")
	if err != nil {
		return err
	}
	supervisor, err := dir.object("supervisor-result.json")
	if err != nil {
		return err
	}
	for _, r := range []evidenceObject{ready, service, supervisor} {
		if !evidenceFields(r, evidenceObject{"attemptId": s.attempt, "planSha256": s.planSHA}) {
			return evIssue("ENVIRONMENT_RECEIPT_IDENTITY")
		}
	}
	if !evidenceFields(ready, evidenceObject{"kind": "hugegraph-http-ready", "declaredMode": mode, "endpoint": s.plan["endpoint"], "javaExecutable": "/opt/jdk/bin/java", "jcmdExecutable": "/opt/jdk/bin/jcmd"}) || evAt(ready, "java.phase") != "server" || !evInt(evAt(ready, "java.pid"), 1) {
		return evIssue("ENVIRONMENT_READY")
	}
	if !evidenceFields(service, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-service-result"}) || !evidenceFields(supervisor, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-environment-result"}) {
		return evIssue("ENVIRONMENT_RECEIPT_TYPE")
	}
	phases := asList(service["outcomes"])
	if !evSame(evListField(phases, "phase"), []string{"java-version", "init", "server"}) {
		return evIssue("ENVIRONMENT_PHASE_INVENTORY")
	}
	for _, r := range phases[:2] {
		if !evidenceFields(asObject(r), evidenceObject{"reason": "process-exit", "exitCodeBeforeShutdown": 0.0}) {
			return evIssue("ENVIRONMENT_INITIALIZATION")
		}
	}
	last := asObject(phases[2])
	term := asObject(last["termination"])
	if !evidenceNull(service, "error") || !evidenceFields(supervisor, evidenceObject{"error": nil, "created": true}) || !evidenceFields(last, evidenceObject{"phase": "server", "reason": "stop-requested", "ready": true}) ||
		!evidenceFields(term, evidenceObject{"termSent": true, "killSent": false, "mainReaped": true, "groupGone": true, "cleanupComplete": true}) || !slices.Contains([]float64{0, 143, -15}, evidenceNumber(term, "exitCode")) {
		return evIssue("ENVIRONMENT_STOP_FAILED")
	}
	b := asObject(evAt(s.plan, "settings.budget"))
	if !withinInt(service["logBytes"], 0, evidenceNumber(b, "maxLogBytes")) || !(evidenceNumber(service, "elapsedSeconds") >= 0 && evidenceNumber(service, "elapsedSeconds") <= evidenceNumber(b, "wallSeconds")+evidenceNumber(b, "shutdownSeconds")+2) {
		return evIssue("ENVIRONMENT_SERVICE_BUDGET")
	}
	before, err := dir.object("container-before-start.json")
	if err != nil {
		return err
	}
	final, err := dir.object("container-final.json")
	if err != nil {
		return err
	}
	if err = s.targetContainer(before); err != nil {
		return err
	}
	if err = s.targetContainer(final); err != nil {
		return err
	}
	if before["Id"] != final["Id"] || evAt(before, "State.Status") != "created" || !evidenceFields(asObject(final["State"]), evidenceObject{"Status": "exited", "Running": false, "OOMKilled": false, "ExitCode": 0.0}) {
		return evIssue("ENVIRONMENT_CONTAINER_STOP")
	}
	s.ready, s.final, s.container = ready, final, asText(final["Id"])
	return nil
}
func (dir evidenceRoot) environment(shared sharedStudy, mode, boot, endpoint string) (*environmentStudy, error) {
	plan, raw, err := dir.document("plan.json", 8<<20)
	if err != nil {
		return nil, err
	}
	lock, err := dir.object("plan.lock.json")
	if err != nil {
		return nil, err
	}
	s := &environmentStudy{plan: plan, planSHA: evidenceSHA(raw), attempt: asText(plan["attemptId"])}
	if !evidenceFields(plan, evidenceObject{"schemaVersion": 1.0, "kind": "hugegraph-http-environment-plan", "endpoint": endpoint, "containerName": "hgbench-http-" + s.attempt}) ||
		!studyID.MatchString(s.attempt) || !evidenceFields(lock, evidenceObject{"planSha256": s.planSHA, "attemptId": s.attempt}) || evAt(plan, "settings.mode") != mode {
		return nil, evIssue("ENVIRONMENT_PLAN_IDENTITY")
	}
	if err = s.configuration(dir, shared, mode); err != nil {
		return nil, err
	}
	if err = s.formal(dir, boot); err != nil {
		return nil, err
	}
	if err = s.lifecycle(dir, mode); err != nil {
		return nil, err
	}
	s.pre, err = dir.child("work/mode-pre").modeProbe(plan, s.ready, s.final, mode, boot)
	if err != nil {
		return nil, err
	}
	s.post, err = dir.child("work/mode-post").modeProbe(plan, s.ready, s.final, mode, boot)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(s.pre.identity, s.post.identity) {
		return nil, evIssue("MODE_PROCESS_REPLACED_DURING_ARM")
	}
	return s, nil
}
