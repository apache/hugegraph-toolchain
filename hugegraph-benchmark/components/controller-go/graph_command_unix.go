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
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func standaloneGraphImport(opts map[string]any) bool {
	// An explicit SDK dispatcher or non-default OpenSSL mode requires its
	// original transport. Select it before acquiring any workspace or target.
	target, _ := opts["graphUrl"].(string)
	https := strings.HasPrefix(target, "https://")
	if (!https && !strings.HasPrefix(target, "http://")) || os.Getenv("NODE_OPTIONS") != "" || os.Getenv("NODE_USE_ENV_PROXY") != "" ||
		https && (os.Getenv("NODE_TLS_REJECT_UNAUTHORIZED") != "" || os.Getenv("OPENSSL_CONF") != "") {
		return false
	}
	name, _ := opts["authorizationEnv"].(string)
	if name != "" && (!loaderToken.MatchString(name) || strings.IndexFunc(os.Getenv(name), func(r rune) bool { return r < 32 || r > 126 }) >= 0) {
		return false
	}
	return true
}

// POSIX pathToFileURL spelling is part of the v1 wrapper's checksum.
func loaderLogURL(path string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	out.WriteString("file://")
	for i := 0; i < len(path); i++ {
		c := path[i]
		if c <= 32 || c >= 127 || strings.ContainsRune("\"#%<>?[\\]^`{|}~", rune(c)) {
			out.WriteByte('%')
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

type graphDirectImport struct {
	source                      graphImportSource
	out                         importPreview
	home, alias, authEnv, lease string
	existing                    bool
	tuning                      json.RawMessage
}

func canonicalImportDigest(raw json.RawMessage) (string, error) {
	var value any
	if len(raw) == 0 || escapedSurrogate.Match(raw) || json.Unmarshal(raw, &value) != nil {
		return "", errProtocolCompatibility
	}
	canonical, ok := protocolJSON(value)
	if !ok {
		return "", errProtocolCompatibility
	}
	return valueDigest(canonical)
}

func (g *graphDirectImport) bind(ctx context.Context) (json.RawMessage, graphHTTPSettings, error) {
	var httpSettings graphHTTPSettings
	u, err := url.Parse(g.out.URL)
	if err != nil {
		return nil, httpSettings, errProtocolCompatibility
	}
	base := u.Scheme + "://" + strings.ToLower(u.Hostname())
	standard := 80
	if u.Scheme == "https" {
		standard = 443
	}
	port := standard
	if u.Port() != "" {
		port, _ = strconv.Atoi(u.Port())
	}
	if !loaderHost.MatchString(base) || port < 1 || port > 65535 {
		return nil, httpSettings, errProtocolCompatibility
	}
	origin := base
	if port != standard {
		origin += ":" + strconv.Itoa(port)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	space := "DEFAULT"
	if len(parts) == 4 {
		space = parts[1]
	}
	t := struct {
		Origin string `json:"origin"`
		Host   string `json:"host"`
		Port   int    `json:"port"`
		Graph  string `json:"graph"`
		Space  string `json:"graphSpace"`
	}{origin, base, port, parts[len(parts)-1], space}
	dir := g.out.Out
	runtime, issue := inspectLoader(ctx, g.home, dir, loaderLogURL(filepath.Join(dir, "loader-log4j2.xml")))
	if issue != nil {
		if issue.Op != "" {
			return nil, httpSettings, graphFetchError(loaderFileDiagnostic(issue))
		}
		code := issue.Code
		if code == "" {
			code = "GRAPH_LOADER"
		}
		return nil, httpSettings, planFault(code, issue.Message)
	}
	target, _ := jsJSON(t)
	alias, _ := jsJSON(g.alias)
	minimum, _ := jsJSON(g.out.Minimum)
	auth := json.RawMessage("null")
	if g.authEnv != "" {
		auth, _ = jsJSON(g.authEnv)
	}
	b := graphImportBinding{LeaseID: g.lease, OwnerPID: os.Getpid(), Out: dir, SourceDigest: g.source.SourceDigest, MappingDigest: g.source.MappingDigest, Existing: g.existing, Scale: g.source.Scale, Runtime: runtime, Target: target, Tuning: g.tuning, Minimum: minimum, Alias: alias, AuthorizationEnv: auth}
	prior := func() (json.RawMessage, string, error) {
		raw, ok := loaderMetadata(filepath.Join(dir, "state.json"))
		if !ok {
			return nil, "", errProtocolCompatibility
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil || obj == nil || !plainConfig(obj) {
			return nil, "", errProtocolCompatibility
		}
		// Match JSON.parse/stringify numeric spelling and preserve insertion
		// order. Duplicate or exceptional extension keys use the original reader.
		var compact bytes.Buffer
		if err := writeMappingValue(&compact, json.NewDecoder(bytes.NewReader(raw))); err != nil {
			return nil, "", errProtocolCompatibility
		}
		return compact.Bytes(), "", nil
	}
	state, err := b.freeze(canonicalImportDigest, prior, func(name string, raw json.RawMessage) error {
		return withImportLease(dir, g.lease, os.Getpid(), func() error { return writeSnapshotJSON(filepath.Join(dir, name), raw) })
	})
	return state, graphHTTPSettings{Origin: origin, GraphPath: strings.TrimSuffix(u.Path, "/"), AuthorizationEnv: g.authEnv, UserAgent: "node"}, err
}

type rankedLoaderJob struct {
	job   *plannedLoaderJob
	shard graphWriteShard
	rank  int
}

func nativeGraphJobs(source graphImportSource, config string) ([]rankedLoaderJob, error) {
	jobs, err := planLoaderJobs(source.PreparedFile, config, source.SourceDigest)
	if err != nil {
		return nil, err
	}
	ordered := make([]rankedLoaderJob, 0, len(jobs))
	for i := range jobs {
		j := &jobs[i]
		rows := j.Mapping.Vertices
		rank, category := 0, "vertices"
		if len(rows) == 0 {
			rows = j.Mapping.Edges
			rank, category = 2, "edges"
		}
		var row struct{ Label string }
		if len(rows) != 1 || json.Unmarshal(rows[0], &row) != nil || row.Label == "" {
			return nil, errProtocolCompatibility
		}
		if category == "edges" && row.Label == "person_knows_person" {
			rank = 1
		}
		raw, err := jsJSON(j.Request)
		if err != nil {
			return nil, err
		}
		digest, err := canonicalImportDigest(raw)
		if err != nil {
			return nil, err
		}
		s := j.Request.Shard
		ordered = append(ordered, rankedLoaderJob{j, graphWriteShard{importShard{category, row.Label, s.Records}, s.ID, digest}, rank})
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].rank < ordered[j].rank })
	return ordered, nil
}
func verifyGraphPrefix(dir string, state *graphState, jobs []rankedLoaderJob) error {
	var acks []string
	var n int
	if json.Unmarshal(state.get("acknowledgements"), &acks) != nil || acks == nil || json.Unmarshal(state.get("completedShards"), &n) != nil {
		return errProtocolCompatibility
	}
	if n != len(acks) || n > len(jobs) {
		return planFault("GRAPH_IMPORT_STATE", "Acknowledged prefix differs; inspect the original evidence")
	}
	entries := make([]importPrefixEntry, len(acks))
	for i, d := range acks {
		r, _ := jsJSON(jobs[i].job.Request)
		entries[i] = importPrefixEntry{d, r}
	}
	checked, err := checkImportPrefix(dir, entries)
	if err == nil && checked != len(entries) {
		return errProtocolCompatibility
	}
	return err
}

func graphAbort(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return graphFetchError("TimeoutError: The operation was aborted due to timeout")
	}
	if errors.Is(err, context.Canceled) {
		return graphFetchError("AbortError: This operation was aborted")
	}
	return err
}

// The CLI and SDK consume the same ordered jobs and validated prefix. Binding
// only reads local evidence, so an older job format can use its original reader.
type boundGraphWrites struct {
	plan   graphWritePlan
	state  *graphState
	schema graphSchemaPlan
	jobs   []rankedLoaderJob
	cached []string
}

func bindGraphWrites(source graphImportSource, raw json.RawMessage, dir, lease string, owner int, minimum json.Number) (*boundGraphWrites, error) {
	jobs, err := nativeGraphJobs(source, filepath.Join(dir, "loader.json"))
	if err != nil {
		return nil, err
	}
	if len(jobs) == 0 || jobs[0].job.Request.Target == nil {
		return nil, errProtocolCompatibility
	}
	state, err := readGraphState(raw)
	if err != nil {
		return nil, errProtocolCompatibility
	}
	if err := verifyGraphPrefix(dir, state, jobs); err != nil {
		return nil, err
	}
	var stage string
	if json.Unmarshal(state.get("stage"), &stage) != nil {
		return nil, errProtocolCompatibility
	}
	schema := graphSchemaPlan{stage, filepath.Join(filepath.Dir(source.PreparedFile), graphInventory), source.InventoryDigest}
	plan := graphWritePlan{Directory: dir, LeaseID: lease, OwnerPID: owner, SourceDigest: source.SourceDigest, Target: *jobs[0].job.Request.Target, Vertices: source.Vertices, Edges: source.Edges, Minimum: minimum}
	for _, j := range jobs {
		plan.Shards = append(plan.Shards, j.shard)
	}
	return &boundGraphWrites{plan: plan, state: state, schema: schema, jobs: jobs}, nil
}

func (b *boundGraphWrites) execute(ctx context.Context, query schemaTransport, write func(string, json.RawMessage) error, load func(int) (json.RawMessage, error)) (graphWriteResult, error) {
	if err := b.schema.prepare(func(stage string) error {
		b.state.set("stage", stage)
		return write("state.json", b.state.wire())
	}, query); err != nil {
		return graphWriteResult{}, err
	}
	b.plan.State = b.state.wire()
	return b.plan.execute(func() error {
		if ctx.Err() != nil {
			return errors.New("Error: Cancelled/deadline reached; do not retry writes")
		}
		return nil
	}, load, write)
}

func (b *boundGraphWrites) load(ctx context.Context, i int) (graphShardReply, error) {
	job := b.jobs[i].job
	raw, err := jsJSON(job)
	if err != nil {
		return graphShardReply{}, err
	}
	if b.cached == nil {
		var rt plannedRuntime
		if err := json.Unmarshal(job.Runtime, &rt); err != nil {
			return graphShardReply{}, err
		}
		b.cached = make([]string, len(rt.Files))
	}
	op := graphShardOperation{i, raw, b.cached}
	reply := op.run(ctx, b.plan.Directory)
	if len(reply.Signatures) > 0 {
		b.cached = reply.Signatures
	}
	return reply, nil
}

func (g *graphDirectImport) execute(ctx context.Context) (graphWriteResult, error) {
	var result graphWriteResult
	raw, httpSettings, err := g.bind(ctx)
	if err != nil {
		return result, err
	}
	minimum, _ := jsJSON(g.out.Minimum)
	b, err := bindGraphWrites(g.source, raw, g.out.Out, g.lease, os.Getpid(), json.Number(minimum))
	if err != nil {
		return result, err
	}
	client, err := httpSettings.client()
	if err != nil {
		return result, err
	}
	defer client.CloseIdleConnections()
	return b.execute(ctx, func(op schemaRequest) ([]byte, error) {
		q, cancel := context.WithTimeout(ctx, 180*time.Second)
		defer cancel()
		reply, err := httpSettings.request(q, client, op)
		return reply, graphAbort(err)
	}, func(name string, body json.RawMessage) error {
		return writeLeasedImport(g.out.Out, g.lease, os.Getpid(), name, body)
	}, func(i int) (json.RawMessage, error) {
		reply, err := b.load(ctx, i)
		if err != nil {
			return nil, err
		}
		if reply.Ack != nil {
			return jsJSON(reply.Ack)
		}
		if reply.File != nil {
			return nil, graphFetchError(loaderFileDiagnostic(reply.File))
		}
		if reply.Fault != nil {
			return nil, reply.Fault
		}
		if reply.Aborted {
			if ctx.Err() != nil {
				return nil, graphAbort(ctx.Err())
			}
			return nil, checkpointFault("CANCELLED", "Loader cancelled before dispatch", 4)
		}
		if reply.Compatibility != "" {
			// The durable load checkpoint prevents replay after a handoff.
			g.existing = true
			return nil, errProtocolCompatibility
		}
		return nil, errors.New("Missing graph shard acknowledgement")
	})
}

func runGraphImportCommand(parent context.Context, a componentAction, dist string, contract json.RawMessage, source graphImportSource, home string, description importPreview, pretty bool) (code int) {
	opts := a.optionValues()
	compat := func(reservation map[string]any) int {
		call := a
		if reservation != nil {
			call.Options = append(slices.Clone(a.Options), [2]any{"reservedImport", reservation})
		}
		c, _ := runWorkflowCommand(parent, call, dist, pretty, nil, nil)
		return c
	}
	var schema struct {
		Properties struct {
			Loader struct{ Default json.RawMessage }
		}
	}
	tuning, provided := opts["loader"].(json.RawMessage)
	if !provided {
		if json.Unmarshal(contract, &schema) != nil || len(schema.Properties.Loader.Default) == 0 {
			return compat(nil)
		}
		tuning = schema.Properties.Loader.Default
	}
	if parent.Err() != nil {
		return loaderPlanError(graphAbort(parent.Err()))
	}
	if err := os.MkdirAll(filepath.Dir(description.Out), 0700); err != nil {
		return compat(nil)
	}
	err := os.Mkdir(description.Out, 0700)
	existing := errors.Is(err, os.ErrExist)
	if err != nil && !existing {
		return compat(nil)
	}
	if existing && opts["resume"] != true {
		return usageError("GRAPH_IMPORT_EXISTS", "Use --resume for this import or choose a new output")
	}
	lease, err := changeImportLock(description.Out, os.Getpid(), true, "")
	if err != nil {
		return loaderPlanError(err)
	}
	reservation := map[string]any{"existing": existing}
	if !lease.Handled {
		return compat(reservation)
	}
	released := false
	release := func() error {
		if released {
			return nil
		}
		released = true
		_, err := changeImportLock(description.Out, os.Getpid(), false, lease.ID)
		return err
	}
	defer release()
	parent, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(parent, time.Duration(description.Budget)*time.Millisecond)
	defer cancel()
	alias, _ := opts["traversalSource"].(string)
	env, _ := opts["authorizationEnv"].(string)
	g := graphDirectImport{source: source, out: description, home: home, alias: alias, authEnv: env, lease: lease.ID, existing: existing, tuning: tuning}
	result, err := g.execute(ctx)
	if errors.Is(err, errProtocolCompatibility) {
		if ctx.Err() != nil {
			if e := release(); e != nil {
				return loaderPlanError(e)
			}
			return loaderPlanError(graphAbort(ctx.Err()))
		}
		deadline, _ := ctx.Deadline()
		reservation["existing"] = g.existing
		reservation["leaseId"] = lease.ID
		reservation["ownerPID"] = os.Getpid()
		reservation["deadlineUnixMs"] = deadline.UnixMilli()
		call := a
		call.Options = append(slices.Clone(a.Options), [2]any{"reservedImport", reservation})
		code, _ := runWorkflowCommand(ctx, call, dist, pretty, release, nil)
		return code
	}
	if e := release(); e != nil {
		return loaderPlanError(e)
	}
	if err != nil {
		var p *os.PathError
		if errors.As(err, &p) {
			return commandError("INTERNAL_ERROR", loaderFileDiagnostic(artifactIO(p.Op, p.Path, p.Err)), 6)
		}
		return loaderPlanError(err)
	}
	reply := struct {
		importPreview
		Status string `json:"status"`
		graphWriteResult
		DatasetVerified     bool `json:"datasetVerified"`
		PerformanceAccepted bool `json:"performanceAccepted"`
	}{importPreview: description, Status: "completed", graphWriteResult: result}
	wire, err := jsJSON(reply)
	if err != nil {
		return loaderPlanError(err)
	}
	return output("graph.import", json.RawMessage(wire), pretty)
}
