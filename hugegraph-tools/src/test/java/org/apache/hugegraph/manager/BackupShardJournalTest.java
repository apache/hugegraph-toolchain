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

import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.channels.SeekableByteChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.AccessDeniedException;
import java.nio.file.DirectoryNotEmptyException;
import java.nio.file.FileSystemException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.List;

import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class BackupShardJournalTest {

    private static final String FIRST_RECORD = "{\"start\":\"first\"}";
    private static final String NEXT_RECORD = "{\"start\":\"next\"}";

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test
    public void testFailedPartialAppendRollsBackBeforeNextRecord() throws IOException {
        Assert.assertEquals(List.of(FIRST_RECORD, NEXT_RECORD), this.appendAfterFailure(false));
    }

    @Test
    public void testNextRecordGetsOwnLineWhenRollbackFails() throws IOException {
        Assert.assertEquals(List.of(FIRST_RECORD, "{", NEXT_RECORD), this.appendAfterFailure(true));
    }

    @Test
    public void testShardDiagnosticFailureRetainsOnlyRecognizedReasons() {
        String source = "/private/source";
        String target = "/private/target";
        Assert.assertEquals("FileSystemException: No space left on device", BackupManager.shardDiagnosticFailure(
                new FileSystemException(source, target, "No space left on device")));
        Assert.assertEquals("FileSystemException: Is a directory", BackupManager.shardDiagnosticFailure(
                new FileSystemException(source, target, "Is a directory")));
        Assert.assertEquals("DirectoryNotEmptyException: Directory not empty",
                            BackupManager.shardDiagnosticFailure(new DirectoryNotEmptyException(target)));
        Assert.assertEquals("AccessDeniedException: Permission denied", BackupManager.shardDiagnosticFailure(
                new AccessDeniedException(source, target, "untrusted provider message")));
        Assert.assertEquals("FileSystemException", BackupManager.shardDiagnosticFailure(
                new FileSystemException(source, target, "unexpected reason containing " + target)));
        Assert.assertEquals("IOException: No space left on device", BackupManager.shardDiagnosticFailure(
                new IOException("No space left on device")));
        Assert.assertEquals("IOException", BackupManager.shardDiagnosticFailure(new IOException(target)));
    }

    private List<String> appendAfterFailure(boolean failTruncate) throws IOException {
        Path journal = this.temporary.newFile("shards.jsonl").toPath();
        Files.write(journal, record(FIRST_RECORD));
        try (SeekableByteChannel channel = Files.newByteChannel(journal, StandardOpenOption.READ,
                                                               StandardOpenOption.WRITE)) {
            SeekableByteChannel failing = new PartialWriteChannel(channel, failTruncate);
            IOException failure = (IOException) Assert.assertThrows(
                    IOException.class,
                    () -> BackupManager.appendShardRecord(failing, record("{\"start\":\"failed\"}")));
            Assert.assertEquals("partial write", failure.getMessage());
            Assert.assertEquals(failTruncate ? 1 : 0, failure.getSuppressed().length);
            BackupManager.appendShardRecord(channel, record(NEXT_RECORD));
        }
        return Files.readAllLines(journal);
    }

    private static byte[] record(String value) {
        return (value + "\n").getBytes(StandardCharsets.UTF_8);
    }

    private static class PartialWriteChannel implements SeekableByteChannel {

        private final SeekableByteChannel channel;
        private final boolean failTruncate;
        private boolean wrotePrefix;

        PartialWriteChannel(SeekableByteChannel channel, boolean failTruncate) {
            this.channel = channel;
            this.failTruncate = failTruncate;
        }

        @Override
        public int read(ByteBuffer buffer) throws IOException {
            return this.channel.read(buffer);
        }

        @Override
        public int write(ByteBuffer buffer) throws IOException {
            if (this.wrotePrefix) {
                throw new IOException("partial write");
            }
            int oldLimit = buffer.limit();
            try {
                buffer.limit(buffer.position() + 1);
                int written = this.channel.write(buffer);
                this.wrotePrefix = true;
                return written;
            } finally {
                buffer.limit(oldLimit);
            }
        }

        @Override
        public long position() throws IOException {
            return this.channel.position();
        }

        @Override
        public SeekableByteChannel position(long position) throws IOException {
            this.channel.position(position);
            return this;
        }

        @Override
        public long size() throws IOException {
            return this.channel.size();
        }

        @Override
        public SeekableByteChannel truncate(long size) throws IOException {
            if (this.failTruncate) {
                throw new IOException("truncate failed");
            }
            this.channel.truncate(size);
            return this;
        }

        @Override
        public boolean isOpen() {
            return this.channel.isOpen();
        }

        @Override
        public void close() throws IOException {
            this.channel.close();
        }
    }
}
