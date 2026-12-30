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

package org.apache.hugegraph.loader.failure;

import java.io.BufferedOutputStream;
import java.io.BufferedReader;
import java.io.BufferedWriter;
import java.io.DataOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStreamWriter;
import java.io.RandomAccessFile;
import java.nio.charset.Charset;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.attribute.PosixFileAttributeView;
import java.nio.file.attribute.PosixFileAttributes;

import org.apache.commons.io.FileUtils;
import org.apache.hugegraph.loader.constant.Constants;
import org.apache.hugegraph.loader.exception.InsertException;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.exception.ParseException;
import org.apache.hugegraph.loader.exception.ReadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.util.LoadUtil;
import org.apache.hugegraph.util.JsonUtil;
import org.apache.hugegraph.util.Log;
import org.slf4j.Logger;

import com.google.common.hash.HashFunction;
import com.google.common.hash.Hashing;

public final class FailLogger {

    private static final Logger LOG = Log.logger(FailLogger.class);
    private static final HashFunction ROW_HASH = Hashing.murmur3_128();

    private final boolean replay;
    private final InputStruct struct;
    private final Path published;
    private final File file;
    private final FailWriter writer;

    public FailLogger(LoadContext context, InputStruct struct) {
        this.replay = context.options().failureMode;
        this.struct = struct;
        String prefix = LoadUtil.getStructDirPrefix(context.options());
        this.published = Path.of(prefix, Constants.FAILURE_DATA,
                                 this.struct.id() + Constants.FAILURE_SUFFIX).toAbsolutePath();
        if (this.replay) {
            Path replayStage = null;
            try {
                replayStage = this.createPrivateStage("replay-");
                this.file = this.createStagedFile(replayStage, "rows-").toFile();
            } catch (IOException e) {
                deleteStagedFile(replayStage);
                throw new LoadException("Failed to stage replay failures for '%s'", e, this.published);
            }
        } else {
            this.file = this.published.toFile();
        }
        LOG.info("The failure data path of input struct {} is at {}: ",
                 struct.id(), this.file);
        String charset = this.struct.input().charset();
        this.writer = new FailWriter(this.file, charset, context.options().incrementalMode);
    }

    public void write(ReadException e) {
        this.writer.write(e);
    }

    public void write(ParseException e) {
        this.writer.write(e);
    }

    public void write(InsertException e) {
        this.writer.write(e);
    }

    public void cancelReplay() {
        if (!this.replay) {
            throw new IllegalStateException("Only a staged replay can be cancelled");
        }
        this.writer.close();
        this.discardReplayStage();
    }

    public void close() {
        try (FailWriter writer = this.writer) {
            this.writeHeaderIfNeeded();
        }

        if (!this.replay && this.file.length() == 0) {
            LOG.debug("The file {} is empty, delete it", this.file);
            this.file.delete();
        } else {
            // Keep the raw replay stage if the replacement cannot be published.
            this.removeDupLines();
        }
        if (this.replay) {
            this.discardReplayStage();
        }
    }

    private void discardReplayStage() {
        deleteStagedFile(this.file.toPath());
        deleteStagedFile(this.file.toPath().getParent());
    }

    public void discardReplayOutput() {
        try {
            this.writer.close();
        } finally {
            // The next replay only accepts data and header files in this directory.
            if (this.replay) {
                this.discardReplayStage();
            } else {
                deleteStagedFile(this.file.toPath());
            }
        }
    }

    /**
     * Write head to a specialized file, every input struct has one
     */
    private void writeHeaderIfNeeded() {
        // Replay reads the original header and must not overwrite it.
        if (this.struct.input().header() == null || this.replay) {
            return;
        }
        String header = JsonUtil.toJson(this.struct.input().header());
        /*
         * The files under failure path are like:
         * mapping/failure-data/input-1.header
         */
        String fileName = this.struct.id() + Constants.HEADER_SUFFIX;
        File headerFile = this.published.resolveSibling(fileName).toFile();
        String charset = this.struct.input().charset();
        try {
            FileUtils.writeStringToFile(headerFile, header, charset);
        } catch (IOException e) {
            throw new LoadException("Failed to write header '%s'", e);
        }
    }

    private void removeDupLines() {
        Charset charset = Charset.forName(this.struct.input().charset());
        Path source = this.file.toPath();
        Path staging = null;
        Path indexFile = null;
        Path dedupFile = null;
        try {
            staging = this.createPrivateStage("dedup-");
            indexFile = this.createStagedFile(staging, "index-");
            dedupFile = this.createStagedFile(staging, "unique-");
            try (RandomAccessFile records = new RandomAccessFile(indexFile.toFile(), "r");
                 DataOutputStream appends = new DataOutputStream(
                         new BufferedOutputStream(Files.newOutputStream(indexFile), 64 * 1024));
                 BufferedReader reader = new BufferedReader(
                         new InputStreamReader(Files.newInputStream(source), charset));
                 BufferedWriter writer = new BufferedWriter(
                         new OutputStreamWriter(Files.newOutputStream(dedupFile), charset))) {
                FailureRowIndex index = new FailureRowIndex(records, appends);
                for (String tipsLine, dataLine;
                         (tipsLine = reader.readLine()) != null &&
                         (dataLine = reader.readLine()) != null;) {
                    if (index.add(ROW_HASH.hashUnencodedChars(dataLine).asLong(), dataLine)) {
                        writer.write(tipsLine);
                        writer.newLine();
                        writer.write(dataLine);
                        writer.newLine();
                    }
                }
            }
            this.preservePublishedPermissions(dedupFile);
            Files.move(dedupFile, this.published, StandardCopyOption.ATOMIC_MOVE,
                       StandardCopyOption.REPLACE_EXISTING);
        } catch (IOException e) {
            throw new LoadException("Failed to remove duplicate rows from '%s'", e, this.file);
        } finally {
            deleteStagedFile(indexFile);
            deleteStagedFile(dedupFile);
            deleteStagedFile(staging);
        }
    }

    private Path createPrivateStage(String prefix) throws IOException {
        // Stay under the failure directory so its traversal permissions also protect scratch data.
        Path parent = Files.createDirectories(this.published.getParent());
        return Files.createTempDirectory(parent, Constants.FAILURE_STAGE_PREFIX + prefix);
    }

    private Path createStagedFile(Path staging, String prefix) throws IOException {
        // Inherit the failure directory's file ACL before moving the empty file under the stage.
        Path adjacent = Files.createTempFile(this.published.getParent(), Constants.FAILURE_STAGE_FILE_PREFIX + prefix,
                                             Constants.TEMP_SUFFIX);
        return moveIntoStage(adjacent, staging);
    }

    private static Path moveIntoStage(Path adjacent, Path staging) throws IOException {
        try {
            return Files.move(adjacent, staging.resolve(adjacent.getFileName()),
                              StandardCopyOption.ATOMIC_MOVE);
        } catch (IOException e) {
            deleteStagedFile(adjacent);
            throw e;
        }
    }

    private void preservePublishedPermissions(Path completed) throws IOException {
        PosixFileAttributeView target = Files.getFileAttributeView(this.published, PosixFileAttributeView.class);
        if (target != null && Files.exists(this.published)) {
            PosixFileAttributes original = target.readAttributes();
            PosixFileAttributeView replacement = Files.getFileAttributeView(completed, PosixFileAttributeView.class);
            if (!replacement.readAttributes().group().equals(original.group())) {
                replacement.setGroup(original.group());
            }
            replacement.setPermissions(original.permissions());
        }
    }

    private static void deleteStagedFile(Path path) {
        if (path != null) {
            try {
                Files.deleteIfExists(path);
            } catch (IOException e) {
                LOG.warn("Failed to remove failure log staging file {}", path, e);
            }
        }
    }
}
