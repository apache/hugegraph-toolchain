# AGENTS.md

This file provides guidance to AI coding assistants (Claude Code, Cursor, GitHub Copilot, etc.) when working with code in this repository.

## Project Overview

Apache HugeGraph Toolchain - a multi-module Maven project providing utilities for the HugeGraph graph database. It relies on the Java Client to power loaders, CLI tools, and the modernized Hubble platform.

## Build Commands

### Full Build
```bash
mvn clean install -DskipTests -Dmaven.javadoc.skip=true -ntp
```

### Module-Specific Builds

**Java Client:**
```bash
mvn -e compile -pl hugegraph-client -Dmaven.javadoc.skip=true -ntp
```

**Loader (requires client):**
```bash
mvn install -pl hugegraph-client,hugegraph-loader -am -DskipTests -ntp
```

**Hubble (requires client + loader):**
```bash
mvn install -pl hugegraph-client,hugegraph-loader -am -DskipTests -ntp
cd hugegraph-hubble && mvn package -DskipTests -ntp
```

**Tools:**
```bash
mvn install -pl hugegraph-client,hugegraph-tools -am -DskipTests -ntp
```

**Spark Connector:**
```bash
mvn install -pl hugegraph-client,hugegraph-spark-connector -am -DskipTests -ntp
```

**Go Client:**
```bash
cd hugegraph-client-go && make all
```

## Testing

### Client Tests
```bash
cd hugegraph-client
mvn test -Dtest=UnitTestSuite      # Unit tests (no server required)
mvn test -Dtest=ApiTestSuite       # API tests (requires HugeGraph server)
mvn test -Dtest=FuncTestSuite      # Functional tests (requires HugeGraph server)
```

### Loader Tests (profiles)

The functional profiles require a disposable HugeGraph test fixture. They skip without the explicit opt-in below.
```bash
cd hugegraph-loader
mvn test -P unit     # Unit tests
mvn test -P file -Dloader.test.disposable=true     # File source tests
mvn test -P hdfs -Dloader.test.disposable=true     # HDFS tests (requires Hadoop)
mvn test -P jdbc -Dloader.test.disposable=true     # JDBC tests (requires MySQL)
mvn test -P kafka -Dloader.test.disposable=true    # Kafka tests
```

### Hubble Tests
```bash
mvn test -P unit-test -pl hugegraph-hubble/hubble-be -ntp
```

### Tools Tests
```bash
mvn test -Dtest=FuncTestSuite -pl hugegraph-tools -ntp
```

## Code Style

Checkstyle enforced via `tools/checkstyle.xml`:
- Max line length: 120 characters
- 4-space indentation (no tabs)
- No star imports
- No `System.out.println`

Run checkstyle:
```bash
mvn checkstyle:check
```

## Architecture

### Module Dependencies
```
hugegraph-loader, hugegraph-tools, hugegraph-hubble, hugegraph-spark-connector
                            ↓
                    hugegraph-client
                            ↓
                hugegraph-common (external)
```

### Key Patterns

**hugegraph-client** - Manager/Facade pattern:
- `HugeClient` is the entry point providing access to specialized managers
- `SchemaManager`, `GraphManager`, `GremlinManager`, `TraverserManager`, etc.
- Builder pattern for fluent schema creation

**hugegraph-loader** - Pipeline with Factory pattern:
- `InputSource` interface with implementations: `FileSource`, `HDFSSource`, `JDBCSource`, `KafkaSource`, `GraphSource`
- `InputReader.create()` factory method creates appropriate reader for source type

**hugegraph-hubble** - Spring Boot MVC:
- Backend: `controller/` → `service/` → `mapper/` layers
- Frontend: React + TypeScript + MobX + Ant Design
- H2 database for metadata storage

**hugegraph-tools** - Command pattern:
- Manager classes for operations: `BackupManager`, `RestoreManager`, `GraphsManager`

### Key Directories

| Module | Main Code | Package |
|--------|-----------|---------|
| client | `hugegraph-client/src/main/java` | `org.apache.hugegraph` |
| loader | `hugegraph-loader/src/main/java` | `org.apache.hugegraph.loader` |
| hubble-be | `hugegraph-hubble/hubble-be/src/main/java` | `org.apache.hugegraph` |
| hubble-fe | `hugegraph-hubble/hubble-fe/src` | React/TypeScript |
| tools | `hugegraph-tools/src/main/java` | `org.apache.hugegraph` |
| spark | `hugegraph-spark-connector/src/main/scala` | `org.apache.hugegraph.spark` |

## Docker

Run from the Toolchain repository root; the Dockerfiles copy shared SDK helpers.

```bash
# Loader
docker build -f hugegraph-loader/Dockerfile -t hugegraph/hugegraph-loader:latest .

# Hubble
docker build -f hugegraph-hubble/Dockerfile -t hugegraph/hugegraph-hubble:latest .
```

## PR descriptions

Keep PR titles in English, including in localized previews. Preserve code, queries and identifiers.

Use the [template](.github/PULL_REQUEST_TEMPLATE.md) and [writing guide](https://github.com/apache/hugegraph/blob/master/docs/CONTRIBUTING.md#write-the-pr-description).
Open with a plain-language example of the feature, trigger, result and consequence.
Distinguish illustrative examples from reproductions.
For tests, explain the corrected expectation and whether production behavior changes.

Turn raw data into knowledge reviewers can use. Start from the behavior that
must hold. Explain why the old approach fails and why this choice addresses it.
In verification, lead with a **conclusion**. Use short Markdown bullets or a
compact comparison table to show which observation would catch the regression,
what the control rules out and which important risk remains untested.
Distinguish measured results from predictions and label forced mock outcomes.
Keep key evidence visible. Fold long details in a closed `<details>` with a clear `<summary>`.
Omit CI summaries, formatting checks, hashes, job IDs, logs and publishing notes.
Use current defaults unless another configuration matters or is required.
End with one line for **Impact** and **Docs**.

Every PR except a typo-only fix must include **both** under **Main Changes**.

- A compact Unicode diagram in a fenced `text` block. Draw the relationship
  that explains the result. Use timelines for timing, aligned comparisons for
  changes, and trees only for genuine branches. Aim for about 32 columns for
  short diagrams. Preview at 360 px with images hidden.
- One or more inline images with descriptive alt text. Lead with the highest-risk decision.
  Use multiple images when one view would omit an independent mechanism or crowd
  the comparison. Keep interacting steps together. Use prose or a table for simple facts.
  Prefer a GIF when motion explains the change more clearly than stills, as
  in [apache/hugegraph#3653](https://github.com/apache/hugegraph/pull/3653). Make the first
  frame clear on its own. Keep the outcome visible or label intermediate values
  so readers can join mid-loop. Do not use Graphviz or chains of text boxes.

Before requesting review, check rendering and accuracy against the latest diff.
For complex or unfamiliar changes, ask a fresh read-only reviewer when available.
Give them the finished draft and images first. Can they explain the problem,
decision, evidence and limits? Then compare their reading with the diff and
test evidence. Fix material gaps before publishing.
