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
import java.io.DataOutputStream;
import java.io.IOException;
import java.io.RandomAccessFile;
import java.nio.charset.Charset;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.attribute.PosixFilePermissions;
import java.util.List;
import java.util.stream.Stream;

import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.constant.Constants;
import org.apache.hugegraph.loader.exception.InsertException;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.exception.ParseException;
import org.apache.hugegraph.loader.exception.ReadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Assume;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class FailLoggerTest {

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testMultilineDiagnosticsKeepTheOriginalRowsInPairs() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        String json = "{\"name\":\"alice\",\"age\":\"one\\ntwo\"}";
        FailLogger log = this.logger(mapping, StandardCharsets.UTF_8, false, false);

        log.write(new ParseException(json, "invalid number: one\ntwo"));
        log.write(new ReadException("bob,2,extra", "read\r\nerror"));
        log.write(new InsertException("carol,3", "insert\rerror"));
        log.close();

        Assert.assertEquals(List.of("#### PARSE ERROR: invalid number: one\\ntwo", json,
                                    "#### READ ERROR: read\\r\\nerror", "bob,2,extra",
                                    "#### INSERT ERROR: insert\\rerror", "carol,3"),
                            Files.readAllLines(this.failureFile(mapping)));
        this.assertOnlyPublishedFailureFile(mapping);
    }

    @Test
    public void testKeepsDistinctRowsWithTheSameLegacyHash() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        String first = "row-16072,same-columns";
        String second = "row-107911,same-columns";
        FailLogger log = this.logger(mapping, StandardCharsets.UTF_8, false, false);

        log.write(new ParseException(first, "first diagnostic"));
        log.write(new ParseException(second, "second diagnostic"));
        log.write(new ParseException(first, "first repeated"));
        log.close();

        Assert.assertEquals(List.of("#### PARSE ERROR: first diagnostic", first,
                                    "#### PARSE ERROR: second diagnostic", second),
                            Files.readAllLines(this.failureFile(mapping)));
        this.assertOnlyPublishedFailureFile(mapping);
    }

    @Test
    public void testIncrementalAppendRetainsTheFirstDiagnosticAndCharset() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        Charset charset = StandardCharsets.ISO_8859_1;
        FailLogger initial = this.logger(mapping, charset, false, false);
        initial.write(new ParseException("1,café", "first"));
        initial.close();

        FailLogger append = this.logger(mapping, charset, true, false);
        append.write(new ParseException("1,café", "duplicate"));
        append.write(new ParseException("2,thé", "another"));
        append.close();

        Assert.assertEquals(List.of("#### PARSE ERROR: first", "1,café",
                                    "#### PARSE ERROR: another", "2,thé"),
                            Files.readAllLines(this.failureFile(mapping), charset));
        this.assertOnlyPublishedFailureFile(mapping);
    }

    @Test
    public void testReplayKeepsSupplementaryCharacters() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        Charset charset = StandardCharsets.UTF_16LE;
        FailLogger initial = this.logger(mapping, charset, false, false);
        initial.write(new ParseException("0,previous", "existing"));
        initial.close();

        String first = "1," + new String(Character.toChars(0x1F680));
        String second = "2," + new String(Character.toChars(0x1F681));
        FailLogger replay = this.logger(mapping, charset, false, true);
        replay.write(new ParseException(first, "retry first"));
        replay.write(new ParseException(second, "retry second"));
        replay.write(new ParseException(first, "retry duplicate"));
        replay.close();

        Assert.assertEquals(List.of("#### PARSE ERROR: retry first", first,
                                    "#### PARSE ERROR: retry second", second),
                            Files.readAllLines(this.failureFile(mapping), charset));
        this.assertOnlyPublishedFailureFile(mapping);
    }

    @Test
    public void testIndexComparesAllCollidingRecordsAcrossBuffers() throws Exception {
        String prefix = "x".repeat(100_000);
        String first = prefix + (char) 0xD800;
        String second = prefix + (char) 0xD801;
        Path records = this.folder.newFile().toPath();
        try (RandomAccessFile file = new RandomAccessFile(records.toFile(), "r");
             DataOutputStream appends = new DataOutputStream(new BufferedOutputStream(Files.newOutputStream(records)))) {
            FailureRowIndex index = new FailureRowIndex(file, appends);
            Assert.assertTrue(index.add(42L, first));
            Assert.assertTrue(index.add(42L, second));
            Assert.assertTrue(index.add(42L, "shorter row"));
            Assert.assertTrue(index.add(42L, ""));
            Assert.assertFalse(index.add(42L, first));
            Assert.assertFalse(index.add(42L, second));
            Assert.assertFalse(index.add(42L, ""));
            Assert.assertTrue(index.add(43L, "other bucket"));
        }
    }

    @Test
    public void testReplayReadsPublishedRowsWithAbandonedScratch() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        FailLogger log = this.logger(mapping, StandardCharsets.UTF_8, false, false);
        log.write(new ParseException("1,known row", "first"));
        log.close();

        Path failure = this.failureFile(mapping);
        Path staging = Files.createTempDirectory(failure.getParent(), Constants.FAILURE_STAGE_PREFIX + "replay-");
        Files.writeString(staging.resolve("abandoned.temp"), "incomplete scratch");
        Path placeholder = Files.createFile(failure.resolveSibling(Constants.FAILURE_STAGE_FILE_PREFIX +
                                                                   "empty" + Constants.TEMP_SUFFIX));
        LoadOptions options = new LoadOptions();
        options.file = mapping.toString();
        InputStruct struct = new InputStruct(null, null);
        struct.id("people");
        struct.input(new FileSource());
        LoadMapping loadMapping = new LoadMapping(List.of(struct));

        List<InputStruct> replay = loadMapping.structsForFailure(options);
        Assert.assertEquals(1, replay.size());
        Assert.assertEquals(failure.toString(), ((FileSource) replay.get(0).input()).path());

        Files.writeString(placeholder, "unexpected data");
        Assert.assertThrows(IllegalArgumentException.class, () -> loadMapping.structsForFailure(options));
        Files.delete(placeholder);
        Files.createFile(failure.resolveSibling(Constants.FAILURE_STAGE_PREFIX + "invalid.other"));
        Assert.assertThrows(IllegalArgumentException.class, () -> loadMapping.structsForFailure(options));
    }

    @Test
    public void testReplacementKeepsPublishedLogPermissions() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        Assume.assumeTrue(Files.getFileStore(mapping).supportsFileAttributeView("posix"));
        FailLogger initial = this.logger(mapping, StandardCharsets.UTF_8, false, false);
        Path failure = this.failureFile(mapping);
        var permissions = PosixFilePermissions.fromString("rw-r-----");
        Files.setPosixFilePermissions(failure, permissions);
        initial.write(new ParseException("1,known row", "first"));
        initial.close();

        FailLogger retry = this.logger(mapping, StandardCharsets.UTF_8, false, true);
        retry.write(new ParseException("1,known row", "again"));
        retry.close();

        Assert.assertEquals(permissions, Files.getPosixFilePermissions(failure));
        this.assertOnlyPublishedFailureFile(mapping);
    }

    @Test
    public void testReplayCloseFailureKeepsPublishedSourceAndNewRawRows() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        FailLogger initial = this.logger(mapping, StandardCharsets.UTF_8, false, false);
        initial.write(new ParseException("1,previous", "prior failure"));
        initial.close();
        Path published = this.failureFile(mapping);
        byte[] previous = Files.readAllBytes(published);

        FailLogger retry = this.logger(mapping, StandardCharsets.UTF_8, false, true);
        retry.write(new ParseException("2,retry", "new failure"));
        Path staged;
        try (Stream<Path> files = Files.walk(published.getParent())) {
            staged = files.filter(Files::isRegularFile).filter(file -> !file.equals(published))
                          .findFirst().orElseThrow();
        }
        Path rawRows = staged.resolveSibling("saved-raw-rows");
        try {
            Files.move(staged, rawRows);
        } catch (IOException blocked) {
            // Some filesystems prohibit renaming the open writer used to inject the failure.
            retry.close();
            Assume.assumeNoException(blocked);
        }
        Files.createDirectory(staged);
        Files.createFile(staged.resolve("not-a-log"));
        LoadException error = (LoadException) Assert.assertThrows(LoadException.class, retry::close);

        Assert.assertTrue(error.getCause() instanceof IOException);
        Assert.assertArrayEquals(previous, Files.readAllBytes(published));
        Assert.assertEquals(List.of("#### PARSE ERROR: new failure", "2,retry"), Files.readAllLines(rawRows));

        LoadOptions options = new LoadOptions();
        options.file = mapping.toString();
        InputStruct struct = new InputStruct(null, null);
        struct.id("people");
        struct.input(new FileSource());
        List<InputStruct> replay = new LoadMapping(List.of(struct)).structsForFailure(options);
        Assert.assertEquals(1, replay.size());
        Assert.assertEquals(published.toString(), replay.get(0).input().asFileSource().path());
    }

    @Test
    public void testIncompleteReplayKeepsOriginalRows() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        FailLogger initial = this.logger(mapping, StandardCharsets.UTF_8, false, false);
        initial.write(new ParseException("first,bad", "first"));
        initial.write(new ParseException("second,5", "second"));
        initial.close();
        byte[] before = Files.readAllBytes(this.failureFile(mapping));

        for (String reason : List.of("exception", "stop", "prefilter", "edge-limit")) {
            LoadOptions options = new LoadOptions();
            options.file = mapping.toString();
            options.failureMode = true;
            options.usePrefilter = reason.equals("prefilter");
            if (reason.equals("edge-limit")) {
                options.vertexEdgeLimit = 1;
            }
            LoadContext context = LoadContext.forOffline(options, new SchemaCache(null));
            InputStruct input = new InputStruct(null, null);
            input.id("people");
            input.input(new FileSource());
            List<InputStruct> inputs = List.of(input);
            context.summary().initMetrics(new LoadMapping(inputs));
            context.summary().metrics(input).increaseReadSuccess();
            context.failureLogger(input).write(new ParseException("first,bad", "retry"));
            if (reason.equals("stop")) {
                context.stopLoading();
            }
            if (!reason.equals("exception")) {
                context.completeReplay(inputs);
            }
            context.close();
            Assert.assertArrayEquals(before, Files.readAllBytes(this.failureFile(mapping)));
            this.assertOnlyPublishedFailureFile(mapping);
        }
    }

    @Test
    public void testReplayRetiresCleanInputWhenAnotherLogCannotBePublished() throws Exception {
        Path mapping = this.folder.newFile("mapping.json").toPath();
        LoadOptions options = new LoadOptions();
        options.file = mapping.toString();
        options.failureMode = true;
        LoadContext context = LoadContext.forOffline(options, new SchemaCache(null));
        InputStruct failed = new InputStruct(null, null);
        failed.id("failed");
        failed.input(new FileSource());
        InputStruct done = new InputStruct(null, null);
        done.id("people");
        done.input(new FileSource());
        List<InputStruct> inputs = List.of(failed, done);
        context.summary().initMetrics(new LoadMapping(inputs));
        for (InputStruct input : inputs) {
            context.summary().metrics(input).increaseReadSuccess();
        }
        Path pending = this.failureFile(mapping);
        Files.createDirectories(pending.getParent());
        Files.writeString(pending, "#### PARSE ERROR: corrected\nalpha,5\n");
        context.failureLogger(failed).write(new ParseException("beta,bad", "retry"));
        Files.createDirectory(pending.resolveSibling("failed.error"));
        context.completeReplay(inputs);

        Assert.assertThrows(LoadException.class, context::close);
        Assert.assertEquals(0L, Files.size(pending));
    }

    private FailLogger logger(Path mapping, Charset charset, boolean incremental, boolean replay) {
        LoadOptions options = new LoadOptions();
        options.file = mapping.toString();
        options.incrementalMode = incremental;
        options.failureMode = replay;
        FileSource input = new FileSource();
        input.charset(charset);
        InputStruct struct = new InputStruct(null, null);
        struct.id("people");
        struct.input(input);
        return new FailLogger(LoadContext.forOffline(options, new SchemaCache(null)), struct);
    }

    private Path failureFile(Path mapping) {
        return mapping.resolveSibling("mapping").resolve(Constants.FAILURE_DATA)
                      .resolve("people" + Constants.FAILURE_SUFFIX);
    }

    private void assertOnlyPublishedFailureFile(Path mapping) throws Exception {
        Path expected = this.failureFile(mapping);
        try (Stream<Path> files = Files.list(expected.getParent())) {
            Assert.assertEquals(List.of(expected), files.toList());
        }
    }
}
