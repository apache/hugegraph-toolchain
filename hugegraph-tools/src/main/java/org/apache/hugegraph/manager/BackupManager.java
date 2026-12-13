/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

package org.apache.hugegraph.manager;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileNotFoundException;
import java.io.FileWriter;
import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;
import java.nio.channels.SeekableByteChannel;
import java.nio.file.AccessDeniedException;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.DirectoryNotEmptyException;
import java.nio.file.FileSystemException;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.NoSuchFileException;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.nio.file.attribute.BasicFileAttributes;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.locks.Lock;

import org.apache.commons.io.FileUtils;
import org.apache.commons.lang3.StringUtils;
import org.apache.hugegraph.api.API;
import org.apache.hugegraph.base.Directory;
import org.apache.hugegraph.base.Printer;
import org.apache.hugegraph.base.ToolClient;
import org.apache.hugegraph.cmd.SubCommands;
import org.apache.hugegraph.driver.TraverserManager;
import org.apache.hugegraph.exception.ToolsException;
import org.apache.hugegraph.structure.constant.HugeType;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Edges;
import org.apache.hugegraph.structure.graph.Shard;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.structure.graph.Vertices;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.IndexLabel;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.apache.hugegraph.util.E;

import com.fasterxml.jackson.databind.node.ObjectNode;
import com.google.common.collect.ImmutableSet;

public class BackupManager extends BackupRestoreBaseManager {

    private static final String SHARDS_SUFFIX = "_shards";
    private static final String ALL_SHARDS = "_all" + SHARDS_SUFFIX;
    private static final String TIMEOUT_SHARDS = "_timeout" + SHARDS_SUFFIX;
    private static final String LIMIT_EXCEED_SHARDS = "_limit_exceed" + SHARDS_SUFFIX;
    private static final String FAILED_SHARDS = "_failed" + SHARDS_SUFFIX;
    private static final String JOURNAL_EXTENSION = ".jsonl";
    private static final Set<String> SHARD_JOURNALS = Set.of(
            HugeType.VERTEX.string() + TIMEOUT_SHARDS + JOURNAL_EXTENSION,
            HugeType.VERTEX.string() + LIMIT_EXCEED_SHARDS + JOURNAL_EXTENSION,
            HugeType.EDGE.string() + TIMEOUT_SHARDS + JOURNAL_EXTENSION,
            HugeType.EDGE.string() + LIMIT_EXCEED_SHARDS + JOURNAL_EXTENSION);

    public static final int BACKUP_DEFAULT_TIMEOUT = 120;

    private static final String BACKEND = "backend";
    private static final Set<String> BACKENDS_NO_PAGING =
                                     ImmutableSet.of("memory");
    private static final String PAGE_NONE = "";

    private static final AtomicInteger NEXT_ID = new AtomicInteger(0);
    private static final ThreadLocal<Integer> SUFFIX =
            ThreadLocal.withInitial(NEXT_ID::getAndIncrement);

    private long splitSize;
    private String backend;
    private boolean compress;
    private String format;
    private String label;
    private boolean allProperties;
    private List<String> properties;
    private String journalRunId;

    public BackupManager(ToolClient.ConnectionInfo info) {
        super(info, "backup");
        this.backend = this.client.graphs().getGraph(this.graph()).get(BACKEND);
    }

    public void init(SubCommands.Backup backup) {
        super.init(backup);
        this.ensureDirectoryExist(true);
        this.configureBackup(backup);
    }

    public void initForMigration(SubCommands.Backup backup) {
        super.init(backup);
        this.directory().claimMigration();
        this.configureBackup(backup);
    }

    public void backup(SubCommands.Backup backup) {
        super.init(backup);
        try (Directory.BackupClaim ignored = this.directory().claimBackup()) {
            this.configureBackup(backup);
            this.backup(backup.types());
        }
    }

    private void configureBackup(SubCommands.Backup backup) {
        this.initShardJournals();
        this.splitSize(backup.splitSize());
        this.compress = backup.compress;
        this.format = backup.format;
        if (backup.label != null) {
            E.checkArgument(backup.types().size() == 1 &&
                            (backup.types().get(0) == HugeType.VERTEX ||
                             backup.types().get(0) == HugeType.EDGE),
                            "The label can only be set when " +
                            "backup type is vertex or edge");
        }
        this.label = backup.label;
        this.allProperties = backup.allProperties;
        this.properties = backup.properties;
    }

    public void splitSize(long splitSize) {
        E.checkArgument(splitSize >= 1024 * 1024,
                        "Split size must >= 1M, but got %s", splitSize);
        this.splitSize = splitSize;
    }

    public long splitSize() {
        return this.splitSize;
    }

    public void backup(List<HugeType> types) {
        try {
            this.runBackup(() -> this.doBackup(types));
        } finally {
            this.publishShardJournals();
        }
        this.printSummary();
    }

    public void doBackup(List<HugeType> types) {
        this.startTimer();
        for (HugeType type : types) {
            switch (type) {
                case VERTEX:
                    this.backupVertices();
                    break;
                case EDGE:
                    this.backupEdges();
                    break;
                case PROPERTY_KEY:
                    this.backupPropertyKeys();
                    break;
                case VERTEX_LABEL:
                    this.backupVertexLabels();
                    break;
                case EDGE_LABEL:
                    this.backupEdgeLabels();
                    break;
                case INDEX_LABEL:
                    this.backupIndexLabels();
                    break;
                default:
                    throw new AssertionError(String.format(
                              "Bad backup type: %s", type));
            }
        }
    }

    protected void backupVertices() {
        Printer.print("Vertices backup started");
        Printer.printInBackward("Vertices has been backup: ");
        List<Shard> shards = retry(() ->
                             this.client.traverser().vertexShards(splitSize()),
                             "querying shards of vertices");
        this.writeShards(this.allShardsLog(HugeType.VERTEX), shards);
        ShardFailures failures = new ShardFailures();
        for (Shard shard : shards) {
            this.backupVertexShardAsync(shard, failures);
        }
        try {
            this.awaitTasks();
        } finally {
            this.postProcessFailedShards(HugeType.VERTEX, failures);
        }
        Printer.print("%d", this.vertexCounter.get());
        Printer.print("Vertices backup finished: %d",
                      this.vertexCounter.get());
    }

    protected void backupEdges() {
        Printer.print("Edges backup started");
        Printer.printInBackward("Edges has been backup: ");
        List<Shard> shards = retry(() ->
                             this.client.traverser().edgeShards(splitSize()),
                             "querying shards of edges");
        this.writeShards(this.allShardsLog(HugeType.EDGE), shards);
        ShardFailures failures = new ShardFailures();
        for (Shard shard : shards) {
            this.backupEdgeShardAsync(shard, failures);
        }
        try {
            this.awaitTasks();
        } finally {
            this.postProcessFailedShards(HugeType.EDGE, failures);
        }
        Printer.print("%d", this.edgeCounter.get());
        Printer.print("Edges backup finished: %d", this.edgeCounter.get());
    }

    protected void backupPropertyKeys() {
        Printer.print("Property key backup started");
        List<PropertyKey> pks = this.client.schema().getPropertyKeys();
        this.propertyKeyCounter.getAndAdd(pks.size());
        this.backup(HugeType.PROPERTY_KEY, pks);
        Printer.print("Property key backup finished: %d",
                      this.propertyKeyCounter.get());
    }

    protected void backupVertexLabels() {
        Printer.print("Vertex label backup started");
        List<VertexLabel> vls = this.client.schema().getVertexLabels();
        this.vertexLabelCounter.getAndAdd(vls.size());
        this.backup(HugeType.VERTEX_LABEL, vls);
        Printer.print("Vertex label backup finished: %d",
                      this.vertexLabelCounter.get());
    }

    protected void backupEdgeLabels() {
        Printer.print("Edge label backup started");
        List<EdgeLabel> els = this.client.schema().getEdgeLabels();
        this.edgeLabelCounter.getAndAdd(els.size());
        this.backup(HugeType.EDGE_LABEL, els);
        Printer.print("Edge label backup finished: %d",
                      this.edgeLabelCounter.get());
    }

    protected void backupIndexLabels() {
        Printer.print("Index label backup started");
        List<IndexLabel> ils = this.client.schema().getIndexLabels();
        this.indexLabelCounter.getAndAdd(ils.size());
        this.backup(HugeType.INDEX_LABEL, ils);
        Printer.print("Index label backup finished: %d",
                      this.indexLabelCounter.get());
    }

    private void backupVertexShardAsync(Shard shard, ShardFailures failures) {
        this.submit(() -> {
            try {
                this.backupVertexShard(shard, failures);
            } catch (Throwable e) {
                this.logExceptionWithShard(e, HugeType.VERTEX, shard);
                throw e;
            }
        });
    }

    private void backupEdgeShardAsync(Shard shard, ShardFailures failures) {
        this.submit(() -> {
            try {
                this.backupEdgeShard(shard, failures);
            } catch (Throwable e) {
                this.logExceptionWithShard(e, HugeType.EDGE, shard);
                throw e;
            }
        });
    }

    private void backupVertexShard(Shard shard, ShardFailures failures) {
        String desc = String.format("backing up vertices[shard:%s]", shard);
        Vertices vertices = null;
        String page = this.initPage();
        TraverserManager g = client.traverser();
        do {
            String p = page;
            try {
                if (page == null) {
                    vertices = retry(() -> g.vertices(shard), desc);
                } else {
                    vertices = retry(() -> g.vertices(shard, p), desc);
                }
            } catch (ToolsException e) {
                this.exceptionHandler(e, HugeType.VERTEX, shard, failures);
            }
            if (vertices == null) {
                return;
            }
            List<Vertex> vertexList = vertices.results();
            if (vertexList == null || vertexList.isEmpty()) {
                return;
            }
            long count = this.backup(HugeType.VERTEX, SUFFIX.get(), vertexList);

            this.vertexCounter.getAndAdd(count);
            Printer.printInBackward(this.vertexCounter.get());
        } while ((page = vertices.page()) != null);
    }

    private void backupEdgeShard(Shard shard, ShardFailures failures) {
        String desc = String.format("backing up edges[shard %s]", shard);
        Edges edges = null;
        String page = this.initPage();
        TraverserManager g = client.traverser();
        do {
            try {
                String p = page;
                if (page == null) {
                    edges = retry(() -> g.edges(shard), desc);
                } else {
                    edges = retry(() -> g.edges(shard, p), desc);
                }
            } catch (ToolsException e) {
                this.exceptionHandler(e, HugeType.EDGE, shard, failures);
            }
            if (edges == null) {
                return;
            }
            List<Edge> edgeList = edges.results();
            if (edgeList == null || edgeList.isEmpty()) {
                return;
            }
            long count = this.backup(HugeType.EDGE, SUFFIX.get(), edgeList);

            this.edgeCounter.getAndAdd(count);
            Printer.printInBackward(this.edgeCounter.get());
        } while ((page = edges.page()) != null);
    }

    private void backup(HugeType type, List<?> list) {
        String file = type.string();
        this.write(file, type, list, this.compress);
    }

    private long backup(HugeType type, int number, List<?> list) {
        String file = type.string() + number;
        int size = list.size();
        long count = 0L;
        for (int start = 0; start < size; start += BATCH) {
            int end = Math.min(start + BATCH, size);
            count += this.write(file, type, list.subList(start, end),
                                this.compress, this.format, this.label,
                                this.allProperties, this.properties);
        }
        return count;
    }

    private String initPage() {
        return BACKENDS_NO_PAGING.contains(this.backend) ? null : PAGE_NONE;
    }

    private void exceptionHandler(ToolsException e, HugeType type,
                                  Shard shard, ShardFailures failures) {
        String message = e.getMessage();
        switch (type) {
            case VERTEX:
                E.checkState(message.contains("backing up vertices"),
                             "Unexpected exception %s", e);
                break;
            case EDGE:
                E.checkState(message.contains("backing up edges"),
                             "Unexpected exception %s", e);
                break;
            default:
                throw new AssertionError(String.format(
                          "Only VERTEX or EDGE exception is expected, " +
                          "but got '%s' exception", type));
        }
        if (isLimitExceedException(e)) {
            this.recordShardFailure(type, LIMIT_EXCEED_SHARDS, failures.limitExceeded, shard);
        } else if (isTimeoutException(e)) {
            this.recordShardFailure(type, TIMEOUT_SHARDS, failures.timedOut, shard);
        }
        throw e;
    }

    private void recordShardFailure(HugeType type, String suffix, List<Shard> failures, Shard shard) {
        Path report = Paths.get(this.logDir(), type.string() + suffix);
        Path journal = this.activeShardJournal(report.getFileName() + JOURNAL_EXTENSION);
        Lock lock = locks.lock(report.toString());
        try {
            failures.add(shard);
            this.appendShardEvent(journal, shard);
            // Keep the latest single shard available to existing readers during execution.
            this.writeShardReport(report, List.of(shard));
        } finally {
            lock.unlock();
        }
    }

    private Path activeShardJournal(String name) {
        return Paths.get(this.logDir(), this.journalRunId + "-" + name);
    }

    protected void publishShardJournals() {
        for (String name : SHARD_JOURNALS) {
            Path journal = this.activeShardJournal(name);
            try {
                BasicFileAttributes attributes =
                        Files.readAttributes(journal, BasicFileAttributes.class, LinkOption.NOFOLLOW_LINKS);
                // A failed first append can leave an empty file after rollback.
                if (attributes.isRegularFile() && attributes.size() > 0) {
                    replaceShardFile(journal, Paths.get(this.logDir(), name));
                }
            } catch (NoSuchFileException ignored) {
                // This run has no journal of this type to publish.
            } catch (IOException | RuntimeException e) {
                Printer.print("Failed to publish shard journal '%s' (%s)",
                              journal.getFileName(), shardDiagnosticFailure(e));
            }
        }
    }

    private void appendShardEvent(Path journal, Shard shard) {
        try (ByteArrayOutputStream bytes = new ByteArrayOutputStream(LBUF_SIZE);
             FileChannel channel = FileChannel.open(journal, StandardOpenOption.CREATE, StandardOpenOption.READ,
                                                     StandardOpenOption.WRITE, LinkOption.NOFOLLOW_LINKS)) {
            ObjectNode event = this.client.mapper().valueToTree(shard);
            event.put("run_id", this.journalRunId);
            this.client.mapper().writeValue(bytes, event);
            bytes.write('\n');
            appendShardRecord(channel, bytes.toByteArray());
        } catch (IOException | RuntimeException e) {
            Printer.print("Failed to write shard event '%s' (%s)", journal.getFileName(), shardDiagnosticFailure(e));
        }
    }

    // Called with the report lock held. Only the last byte needs to be read, even when the journal is large.
    static void appendShardRecord(SeekableByteChannel channel, byte[] record) throws IOException {
        long originalSize = channel.size();
        boolean interruptedTail = false;
        if (originalSize > 0) {
            ByteBuffer finalByte = ByteBuffer.allocate(1);
            channel.position(originalSize - 1);
            if (channel.read(finalByte) != 1) {
                throw new IOException("Failed to read the end of the shard journal");
            }
            interruptedTail = finalByte.get(0) != '\n';
        }
        channel.position(originalSize);
        try {
            if (interruptedTail) {
                writeFully(channel, ByteBuffer.wrap(new byte[]{'\n'}));
            }
            writeFully(channel, ByteBuffer.wrap(record));
        } catch (IOException writeFailure) {
            try {
                channel.truncate(originalSize);
            } catch (IOException rollbackFailure) {
                writeFailure.addSuppressed(rollbackFailure);
            }
            throw writeFailure;
        }
    }

    private static void writeFully(SeekableByteChannel channel, ByteBuffer bytes) throws IOException {
        while (bytes.hasRemaining()) {
            if (channel.write(bytes) == 0) {
                throw new IOException("No progress writing the shard journal");
            }
        }
    }

    private void logExceptionWithShard(Object e, HugeType type, Shard shard) {
        String fileName = type.string() + FAILED_SHARDS;
        String filePath = Paths.get(this.logDir(), fileName).toString();
        Lock lock = locks.lock(filePath);
        try (FileWriter writer = new FileWriter(filePath, true)) {
            writer.write(shard.toString() + "\n");
            writer.write(exceptionStackTrace(e) + "\n");
        } catch (IOException e1) {
            Printer.print("Failed to write shard '%s' with exception '%s'",
                          shard, e);
        } finally {
            lock.unlock();
        }
    }

    private void postProcessFailedShards(HugeType type, ShardFailures failures) {
        this.finishShardReport(type, TIMEOUT_SHARDS, failures.timedOut);
        this.finishShardReport(type, LIMIT_EXCEED_SHARDS, failures.limitExceeded);
        this.processTimeoutShards(type);
        this.processLimitExceedShards(type);
    }

    private void finishShardReport(HugeType type, String suffix, List<Shard> shards) {
        if (!shards.isEmpty()) {
            this.writeShards(Paths.get(this.logDir(), type.string() + suffix).toString(), shards);
        }
    }

    private void processTimeoutShards(HugeType type) {
        Path path = Paths.get(this.logDir(), type.string() + TIMEOUT_SHARDS);
        File shardFile = path.toFile();
        if (!shardFile.exists() || shardFile.isDirectory()) {
            return;
        }
        Printer.print("Timeout occurs when backup %s shards in file '%s', " +
                      "try to use global option --timeout to increase " +
                      "connection timeout(default is 120s for backup) or use " +
                      "option --split-size to decrease split size",
                      type, shardFile);
    }

    private void processLimitExceedShards(HugeType type) {
        Path path = Paths.get(this.logDir(),
                              type.string() + LIMIT_EXCEED_SHARDS);
        File shardFile = path.toFile();
        if (!shardFile.exists() || shardFile.isDirectory()) {
            return;
        }
        Printer.print("Limit exceed occurs when backup %s shards in file '%s'",
                      type, shardFile);
    }

    private void writeShards(String file, List<Shard> shards) {
        Lock lock = locks.lock(file);
        try {
            this.writeShardReport(Paths.get(file), shards);
        } finally {
            lock.unlock();
        }
    }

    private void writeShardReport(Path file, List<Shard> shards) {
        Path temporary = null;
        try (ByteArrayOutputStream baos = new ByteArrayOutputStream(LBUF_SIZE)) {
            baos.write("{\"shards\": ".getBytes(API.CHARSET));
            this.client.mapper().writeValue(baos, shards);
            baos.write(", \"run_id\": ".getBytes(API.CHARSET));
            this.client.mapper().writeValue(baos, this.journalRunId);
            baos.write("}\n".getBytes(API.CHARSET));
            temporary = File.createTempFile(file.getFileName().toString(), ".tmp", file.getParent().toFile()).toPath();
            Files.write(temporary, baos.toByteArray());
            replaceShardFile(temporary, file);
            temporary = null;
        } catch (IOException | RuntimeException e) {
            Printer.print("Failed to write shard report '%s' (%s)", file.getFileName(), shardDiagnosticFailure(e));
        } finally {
            if (temporary != null) {
                try {
                    Files.deleteIfExists(temporary);
                } catch (IOException | SecurityException e) {
                    Printer.print("Failed to clean up temporary shard report '%s' (%s)",
                                  file.getFileName(), shardDiagnosticFailure(e));
                }
            }
        }
    }

    private static void replaceShardFile(Path source, Path target) throws IOException {
        try {
            Files.move(source, target, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
        } catch (AtomicMoveNotSupportedException e) {
            Files.move(source, target, StandardCopyOption.REPLACE_EXISTING);
        }
    }

    static String shardDiagnosticFailure(Exception failure) {
        String type = failure.getClass().getSimpleName();
        String reason = null;
        if (failure instanceof AccessDeniedException) {
            reason = "Permission denied";
        } else if (failure instanceof DirectoryNotEmptyException) {
            reason = "Directory not empty";
        } else if (failure instanceof IOException) {
            String detail = failure instanceof FileSystemException fileFailure ?
                            fileFailure.getReason() : failure.getMessage();
            if (detail != null) {
                // Use fixed text only. Provider messages can contain paths or arbitrary content.
                reason = switch (detail) {
                    case "No space left on device",
                         "There is not enough space on the disk" -> "No space left on device";
                    case "Disk quota exceeded" -> "Disk quota exceeded";
                    case "Read-only file system" -> "Read-only file system";
                    case "Permission denied" -> "Permission denied";
                    case "Is a directory" -> "Is a directory";
                    case "Not a directory" -> "Not a directory";
                    default -> null;
                };
            }
        }
        return reason == null ? type : type + ": " + reason;
    }

    private String allShardsLog(HugeType type) {
        String shardsFile = type.string() + ALL_SHARDS;
        return Paths.get(this.logDir(), shardsFile).toString();
    }

    protected void initShardJournals() {
        this.journalRunId = UUID.randomUUID().toString();
        this.removeShardsFilesIfExists();
    }

    protected void removeShardsFilesIfExists() {
        File logDir = new File(this.logDir());
        E.checkArgument(logDir.exists() && logDir.isDirectory(),
                        "The log directory '%s' not exists or is file",
                        logDir);
        File[] files = logDir.listFiles();
        for (File file : files) {
            if (SHARD_JOURNALS.contains(file.getName())) {
                requireRegularShardJournal(file.toPath());
            }
        }
        for (File file : files) {
            if (SHARD_JOURNALS.contains(file.getName())) {
                this.removeShardJournal(file.toPath());
            } else if (file.getName().endsWith(SHARDS_SUFFIX)) {
                try {
                    FileUtils.forceDelete(file);
                } catch (IOException e) {
                    if ((e instanceof FileNotFoundException || e.getCause() instanceof NoSuchFileException) &&
                        Files.notExists(file.toPath(), LinkOption.NOFOLLOW_LINKS)) {
                        continue;
                    }
                    throw new ToolsException("Failed to delete shard file " +
                                             "'%s'", file);
                }
            }
        }
    }

    private void removeShardJournal(Path journal) {
        requireRegularShardJournal(journal);
        try {
            Files.deleteIfExists(journal);
        } catch (IOException e) {
            throw new ToolsException("Failed to delete shard journal '%s'", e, journal);
        }
    }

    private static void requireRegularShardJournal(Path journal) {
        try {
            BasicFileAttributes attributes =
                    Files.readAttributes(journal, BasicFileAttributes.class, LinkOption.NOFOLLOW_LINKS);
            if (!attributes.isRegularFile()) {
                throw new ToolsException("Shard journal '%s' is not a regular file", journal);
            }
        } catch (NoSuchFileException ignored) {
            // Another backup can remove a completed journal after the directory listing.
        } catch (IOException e) {
            throw new ToolsException("Failed to inspect shard journal '%s'", e, journal);
        }
    }

    private static boolean isTimeoutException(ToolsException e) {
        return e.getCause() != null && e.getCause().getCause() != null &&
               StringUtils.contains(e.getCause().getCause().getMessage(),
                                    "Read timed out");
    }

    private static boolean isLimitExceedException(ToolsException e) {
        return e.getCause() != null &&
               StringUtils.contains(e.getCause().getMessage(), "Too many records");
    }

    private static class ShardFailures {

        private final List<Shard> timedOut = new ArrayList<>();
        private final List<Shard> limitExceeded = new ArrayList<>();
    }

    private static String exceptionStackTrace(Object e) {
        if (!(e instanceof Throwable t)) {
            return e.toString();
        }
        StringBuilder sb = new StringBuilder();
        sb.append(t.getMessage()).append("\n");
        if (t.getCause() != null) {
            sb.append(t.getCause().toString()).append("\n");
        }
        for (StackTraceElement element : t.getStackTrace()) {
            sb.append(element).append("\n");
        }
        return sb.toString();
    }
}
