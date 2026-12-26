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
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type sf100Study struct {
	dist, node string
	policy     struct {
		Operations      []string
		Stages, Metrics json.RawMessage
		Schemas         map[string]json.RawMessage
	}
}
type sf100Source struct {
	Value  json.RawMessage
	Digest string
}
type sf100Block struct {
	Code    string `json:"code"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

func invalidSf100(msg string) error { return invalidConfig("SF100_CONTRACT_INVALID", msg) }

func (s *sf100Study) source(ctx context.Context, file, kind string) (sf100Source, error) {
	var doc sf100Source
	raw, err := configFile(file, 8<<20)
	if err == nil {
		if kind == "coverage" {
			raw, err = sf100CoverageColumns(raw)
		}
		if err == nil {
			doc.Value, err = normalizeConfigFile(s.policy.Schemas, kind, raw, file)
		}
		if err == nil {
			if kind == "sf100-component" {
				sum := sha256.Sum256(raw)
				doc.Digest = hex.EncodeToString(sum[:])
			}
			return doc, nil
		}
	}
	if !errors.Is(err, errProtocolCompatibility) {
		return doc, err
	}
	// Zod/JSON diagnostics and uncommon string representations are resolved at
	// the document boundary. A component SHA covers the very bytes parsed.
	err = nodeProgramValue(ctx, s.node, "SF100 document", []string{filepath.Join(s.dist, "sf100.js"), "--read-document", kind, file}, nil, &doc)
	return doc, err
}

// The published coverage file also contains human-readable operation metadata.
// Only these three declared fields belong to the v1 identity.
func sf100CoverageColumns(raw json.RawMessage) (json.RawMessage, error) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return nil, errProtocolCompatibility
	}
	values := doc["operations"]
	var rows []map[string]json.RawMessage
	if len(values) == 0 || values[0] != '[' || json.Unmarshal(values, &rows) != nil {
		return nil, errProtocolCompatibility
	}
	ops := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		item := newGraphState()
		for _, key := range []string{"id", "adapterStatus", "fullDriverValidation"} {
			if r := row[key]; r != nil {
				item.set(key, r)
			}
		}
		ops = append(ops, item.wire())
	}
	return jsJSON(map[string]any{"operations": ops})
}

func (s *sf100Study) path(ctx context.Context, base, name string) (string, error) {
	if !needsDriveContext(name) {
		if filepath.IsAbs(name) {
			return filepath.Clean(name), nil
		}
		return configAbs(filepath.Join(base, name))
	}
	var reply struct{ Path string }
	err := nodeProgramValue(ctx, s.node, "SF100 path", []string{filepath.Join(s.dist, "sf100.js"), "--resolve", base, name}, nil, &reply)
	return reply.Path, err
}

type sf100Target struct {
	Deployment string
	Replicas   int64
	Nodes      []struct {
		ID, Host json.RawMessage
		Role     string
	}
}

func (t *sf100Target) topology() (json.RawMessage, error) {
	if t == nil {
		return json.RawMessage("null"), nil
	}
	ids, hosts, stores, drivers, roles := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	count := 0
	for _, n := range t.Nodes {
		if ids[string(n.ID)] {
			return nil, invalidSf100("Node IDs must be unique")
		}
		ids[string(n.ID)] = true
		host := string(n.Host)
		hosts[host], roles[n.Role] = true, true
		if n.Role == "store" {
			count++
			stores[host] = true
		}
		if n.Role == "driver" {
			drivers[host] = true
		}
	}
	for _, role := range []string{"server", "pd", "store", "driver"} {
		if !roles[role] {
			return nil, invalidSf100("Missing target role: " + role)
		}
	}
	scope := "declared-multi-host; live-physical-identity-and-placement-unverified"
	if t.Deployment == "single-host-multi-store" {
		if len(hosts) != 1 {
			return nil, invalidSf100("Single-host calibration requires the same host identity for every role")
		}
		if count < 2 {
			return nil, invalidSf100("Single-host multi-Store calibration requires at least two Store nodes")
		}
		scope = "single-os-host-calibration; shared-cpu-memory-disk; no-cross-host-or-host-failure-claim"
	} else if len(stores) < 2 {
		return nil, invalidSf100("Distributed track requires at least two Store hosts")
	}
	if t.Replicas > int64(count) {
		return nil, invalidSf100("Replica count exceeds Store node count")
	}
	shared := false
	for h := range drivers {
		if stores[h] {
			shared = true
			break
		}
	}
	return orderedObjectJSON(map[string]any{"deployment": t.Deployment, "declaredHosts": len(hosts), "declaredStoreHosts": len(stores), "crossHostBehaviorVerified": false, "driverSharesStoreHost": shared, "comparisonGroup": t.Deployment, "scope": scope}, "deployment declaredHosts declaredStoreHosts crossHostBehaviorVerified driverSharesStoreHost comparisonGroup scope"), nil
}

type sf100PlanView struct {
	Suite, Catalog string
	Workload       struct{ Operations []string }
	Target         *sf100Target
	Budgets        *struct {
		ReserveBytes, WorkspaceBytes string
		Estimate                     json.RawMessage
	}
	Execution struct {
		Restore struct {
			Method   string
			Snapshot json.RawMessage
		}
		Repetitions                                                    int
		TimeCompressionRatio, WarmupSeconds, MeasurementSeconds, Cache json.RawMessage
	}
	Validation struct{ ReferenceBundle json.RawMessage }
	Components map[string]*struct{ Path, SHA256 string }
}

func (s *sf100Study) complete(ops []string) bool {
	if len(ops) != len(s.policy.Operations) {
		return false
	}
	for _, id := range s.policy.Operations {
		if !slices.Contains(ops, id) {
			return false
		}
	}
	return true
}
func (s *sf100Study) checkPlan(p sf100PlanView) (json.RawMessage, error) {
	if !s.complete(p.Workload.Operations) {
		return nil, invalidSf100("SF100 requires each of IC1..14, IS1..7 and IU1..8 exactly once")
	}
	restore := p.Execution.Restore
	if restore.Method == "verified-snapshot" && string(restore.Snapshot) == "null" {
		return nil, invalidSf100("verified-snapshot requires an immutable snapshot manifest")
	}
	if restore.Method == "reload-initial" && string(restore.Snapshot) != "null" {
		return nil, invalidSf100("reload-initial must not name a snapshot")
	}
	if b := p.Budgets; b != nil {
		// Schema-normalized positive decimal strings can exceed uint64.
		a, w := b.ReserveBytes, b.WorkspaceBytes
		if len(a) > len(w) || len(a) == len(w) && a >= w {
			return nil, invalidSf100("Workspace budget must exceed reserved free space")
		}
	}
	return p.Target.topology()
}

type sf100Catalog struct {
	Driver, Reference json.RawMessage
	Assets            []map[string]json.RawMessage
}

func checkSf100Catalog(actual, frozen json.RawMessage) (bool, error) {
	var a, b sf100Catalog
	if json.Unmarshal(actual, &a) != nil || json.Unmarshal(frozen, &b) != nil || len(a.Assets) != 3 || len(b.Assets) != 3 {
		return false, errors.New("Invalid SF100 catalog contract")
	}
	if !bytes.Equal(a.Driver, b.Driver) || !bytes.Equal(a.Reference, b.Reference) {
		return false, invalidSf100("Driver/reference revision differs from the SF100 contract; revise the contract explicitly")
	}
	for i, row := range a.Assets {
		for _, key := range []string{"id", "role", "scale", "url", "updatePartitions"} {
			if !bytes.Equal(row[key], b.Assets[i][key]) {
				return false, invalidSf100("SF100 requires the pinned initial, parameters and numpart-1 update sources in catalog order")
			}
		}
	}
	pending := false
	for i, row := range a.Assets {
		var id string
		_ = json.Unmarshal(row["id"], &id)
		empty := string(row["sha256"]) == "null"
		if empty != (string(row["bytes"]) == "null") {
			return false, invalidSf100("Asset hash and byte count must be frozen together: " + id)
		}
		other := b.Assets[i]
		if !empty && string(other["sha256"]) != "null" && (!bytes.Equal(row["sha256"], other["sha256"]) || !bytes.Equal(row["bytes"], other["bytes"])) {
			return false, invalidSf100("Asset content differs from the frozen SF100 suite: " + id + "; revise the benchmark explicitly")
		}
		pending = pending || empty
	}
	return pending, nil
}

func (s *sf100Study) component(ctx context.Context, base, role, ref, digest string) (json.RawMessage, error) {
	path, err := s.path(ctx, base, ref)
	if err != nil {
		return nil, err
	}
	doc, err := s.source(ctx, path, "sf100-component")
	if err != nil {
		return nil, err
	}
	if doc.Digest != digest {
		return nil, invalidSf100("Component manifest digest mismatch: " + role)
	}
	var m struct {
		Role         string
		Capabilities struct {
			Scale, Checkpoint string
			Operations        []string
		}
	}
	if err = json.Unmarshal(doc.Value, &m); err != nil {
		return nil, err
	}
	if m.Role != role {
		return nil, invalidSf100("Component role mismatch: " + role)
	}
	if m.Capabilities.Scale != "100" {
		return nil, invalidSf100("SF100 component scale mismatch: " + role)
	}
	checkpoint := map[string]string{"converter": "immutable-shard", "loader": "reconcile-before-retry", "driver": "restart-from-restored-state"}[role]
	if m.Capabilities.Checkpoint != checkpoint {
		return nil, invalidSf100("Unsupported checkpoint policy: " + role)
	}
	if role == "driver" && !s.complete(m.Capabilities.Operations) {
		return nil, invalidSf100("Driver must declare all 29 operations exactly once")
	}
	return orderedObjectJSON(map[string]any{"sha256": digest, "manifest": doc.Value}, "sha256 manifest"), nil
}
func (s *sf100Study) run(ctx context.Context, file string, c *catalog) (json.RawMessage, error) {
	if json.Unmarshal(c.Sf100Planning, &s.policy) != nil || len(s.policy.Operations) != 29 || s.policy.Schemas == nil {
		return nil, errors.New("Cannot read SF100 planning contracts")
	}
	for _, key := range []string{"sf100-plan", "sf100-component"} {
		s.policy.Schemas[key] = c.Contracts[key]
	}
	plan, err := s.source(ctx, file, "sf100-plan")
	if err != nil {
		return nil, err
	}
	var p sf100PlanView
	if err = json.Unmarshal(plan.Value, &p); err != nil {
		return nil, err
	}
	topology, err := s.checkPlan(p)
	if err != nil {
		return nil, err
	}
	input, err := s.path(ctx, "", file)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(input)
	path, err := s.path(ctx, base, p.Catalog)
	if err != nil {
		return nil, err
	}
	catalog, err := s.source(ctx, path, "catalog")
	if err != nil {
		return nil, err
	}
	suite := filepath.Join(filepath.Dir(s.dist), "benchmarks", "ldbc-snb-interactive-v1")
	frozen, err := s.source(ctx, filepath.Join(suite, "candidates", "sf100.json"), "catalog")
	if err != nil {
		return nil, err
	}
	pending, err := checkSf100Catalog(catalog.Value, frozen.Value)
	if err != nil {
		return nil, err
	}
	coverage, err := s.source(ctx, filepath.Join(suite, "coverage.json"), "coverage")
	if err != nil {
		return nil, err
	}
	var cols struct {
		Operations []struct{ ID, FullDriverValidation string }
	}
	if err = json.Unmarshal(coverage.Value, &cols); err != nil {
		return nil, err
	}
	var ids []string
	missing := 0
	for _, op := range cols.Operations {
		ids = append(ids, op.ID)
		if op.FullDriverValidation != "passed" {
			missing++
		}
	}
	if !s.complete(ids) {
		return nil, invalidSf100("Bundled coverage must enumerate all 29 operations")
	}
	blocks := []sf100Block{}
	block := func(code, field, message string) { blocks = append(blocks, sf100Block{code, field, message}) }
	if pending {
		block("ASSETS_UNFROZEN", "catalog", "Capture and review SF100 hashes in the dedicated environment")
	}
	if p.Target == nil {
		block("TARGET_REQUIRED", "target", "Declare HStore topology, versions, configs and resources")
	}
	var estimate json.RawMessage
	if p.Budgets == nil {
		block("BUDGET_REQUIRED", "budgets", "Provide per-asset, expansion, workspace and reserve budgets with an estimate")
	} else {
		estimate = p.Budgets.Estimate
	}
	for _, item := range []struct {
		field string
		value json.RawMessage
	}{{"timeCompressionRatio", p.Execution.TimeCompressionRatio}, {"warmupSeconds", p.Execution.WarmupSeconds}, {"measurementSeconds", p.Execution.MeasurementSeconds}, {"cache", p.Execution.Cache}} {
		if string(item.value) == "null" {
			block("EXECUTION_SETTING_REQUIRED", "execution."+item.field, "Pin this setting before execution; no implicit defaults")
		}
	}
	if string(p.Validation.ReferenceBundle) == "null" {
		block("REFERENCE_REQUIRED", "validation.referenceBundle", "Provide the scale-matched validation bundle and provenance")
	}
	components := newGraphState()
	for _, role := range []string{"converter", "loader", "driver"} {
		ref := p.Components[role]
		if ref == nil {
			block("COMPONENT_REQUIRED", "components."+role, "Provide the "+role+" component manifest")
			continue
		}
		id, err := s.component(ctx, base, role, ref.Path, ref.SHA256)
		if err != nil {
			return nil, err
		}
		components.set(role, id)
	}
	if missing > 0 {
		block("OPERATIONS_UNVALIDATED", "workload.operations", fmt.Sprintf("%d/29 operations lack full driver validation", missing))
	}
	block("RUNTIME_NOT_IMPLEMENTED", "executor", "SF100 component dispatch and live verification are not implemented; this output is a planning report")
	identity := orderedObjectJSON(map[string]any{"plan": plan.Value, "catalog": catalog.Value, "coverage": coverage.Value, "components": components.wire()}, "plan catalog coverage components")
	digest, err := sourceValueDigest(identity, func(step planSourceStep, value any) error {
		var reply struct{ Digest string }
		if err := nodeProgramValue(ctx, s.node, "SF100 identity", []string{filepath.Join(s.dist, "sf100.js"), "--identity"}, bytes.NewReader(step.Value), &reply); err != nil {
			return err
		}
		*value.(*string) = reply.Digest
		return nil
	})
	if err != nil {
		return nil, err
	}
	report := newGraphState()
	report.set("schemaVersion", 1)
	report.set("kind", "sf100-planning-report")
	report.set("suite", p.Suite)
	report.set("scale", "100")
	report.set("contractValid", true)
	report.set("executionReady", false)
	report.set("executed", false)
	report.set("officialBenchmarkClaimAllowed", false)
	report.set("topology", topology)
	report.set("digest", digest)
	report.set("identity", identity)
	report.set("blockers", blocks)
	report.set("stages", s.policy.Stages)
	report.set("repetitions", orderedObjectJSON(map[string]any{"count": p.Execution.Repetitions, "repeatStages": []string{"restore", "measure"}, "failedAttempt": "retain-evidence-and-restart"}, "count repeatStages failedAttempt"))
	report.set("requiredMetrics", s.policy.Metrics)
	report.set("resourceEstimate", orderedObjectJSON(map[string]any{"status": "not-measured", "basis": estimate, "totalBytes": nil, "durationSeconds": nil}, "status basis totalBytes durationSeconds"))
	report.set("verificationScope", "local-config-and-component-manifest-only; no-archive-binary-reference-or-live-target-verification")
	return report.wire(), nil
}
func sf100PlanCommand(a componentAction, dist string, c *catalog, pretty bool) int {
	node := os.Getenv("HGBENCH_NODE")
	if node == "" {
		node = "node"
	}
	study := sf100Study{dist: dist, node: node}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	data, err := study.run(ctx, a.Args[0].(string), c)
	if err != nil {
		return commandOutcome(err)
	}
	if a.optionValues()["requireReady"] == true {
		return detailedCommandError("SF100_NOT_READY", "SF100 execution prerequisites are not met", 3, false, data)
	}
	return output(strings.ReplaceAll(a.Path, " ", "."), data, pretty)
}
func sf100PlanSDK(dist string) int {
	in := json.NewDecoder(os.Stdin)
	var req struct{ File, Node string }
	if in.Decode(&req) != nil || req.Node == "" {
		return commandError("INTERNAL_ERROR", "Invalid SF100 plan request", 6)
	}
	ctx, stop := whileConnected(in)
	defer stop()
	study := sf100Study{dist: dist, node: req.Node}
	var c catalog
	artifact, err := os.ReadFile(filepath.Join(dist, "command-catalog.json"))
	if err != nil || json.Unmarshal(artifact, &c) != nil {
		return commandOutcome(errors.New("Cannot read SF100 planning contracts"))
	}
	data, err := study.run(ctx, req.File, &c)
	if err != nil {
		return commandOutcome(err)
	}
	return output("benchmark.plan", data, false)
}
