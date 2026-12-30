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

package org.apache.hugegraph.loader.test.unit;

import java.io.File;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.stream.Collectors;

import org.apache.hadoop.conf.Configuration;
import org.apache.hadoop.fs.FileStatus;
import org.apache.hadoop.fs.FileSystem;
import org.apache.hadoop.fs.FilterFileSystem;

import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.reader.Readable;
import org.apache.hugegraph.loader.reader.hdfs.HDFSFileReader;
import org.apache.hugegraph.loader.source.InputSource;
import org.apache.hugegraph.loader.source.hdfs.HDFSSource;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class HDFSFileReaderTest {

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testEachDirectFileIsScannedOnce() throws Exception {
        File dir = this.folder.newFolder();
        Files.writeString(dir.toPath().resolve("person-1.csv"), "name\nmarko\n");
        Files.writeString(dir.toPath().resolve("person-2.csv"), "name\nvadas\n");

        this.assertScannedFiles(dir, Set.of("person-1.csv", "person-2.csv"));
    }

    @Test
    public void testFileNumbersFollowSortedRelativeNames() throws Exception {
        File dir = this.folder.newFolder();
        Path nested = Files.createDirectory(dir.toPath().resolve("a"));
        Files.writeString(nested.resolve("x.csv"), "name\nfixture\n");
        Files.writeString(dir.toPath().resolve("a-1.csv"), "name\nfixture\n");

        ScannableReader reader = new ScannableReader(this.source(dir)) {
            @Override
            public FileSystem getFileSystem(Configuration configuration) throws IOException {
                return new FilterFileSystem(super.getFileSystem(configuration)) {
                    @Override
                    public FileStatus[] listStatus(org.apache.hadoop.fs.Path path) throws IOException {
                        FileStatus[] statuses = super.listStatus(path);
                        // Force directory a to be traversed before sibling a-1.csv.
                        Arrays.sort(statuses, Comparator.comparing(status -> status.getPath().getName()));
                        return statuses;
                    }
                };
            }
        };
        try {
            List<Readable> files = reader.scan();
            files.sort(Comparator.comparing(Readable::name));
            Assert.assertEquals(List.of("a-1.csv", "a/x.csv"),
                                files.stream().map(Readable::name).collect(Collectors.toList()));
            for (int i = 0; i < files.size(); i++) {
                Readable file = files.get(i);
                int number = i + 1;
                Assert.assertEquals(number, file.diagnosticFileNumber());
                Assert.assertContains("file #" + number, file.toString());
                Assert.assertFalse(file.toString().contains(file.name()));
            }
        } finally {
            reader.closeFileSystem(reader.fileSystem());
        }
    }

    @Test
    public void testScanPreservesFileAndDirectoryFilters() throws Exception {
        File dir = this.folder.newFolder();
        Files.writeString(dir.toPath().resolve("person.csv"), "name\nmarko\n");
        Files.writeString(dir.toPath().resolve("person.dat"), "name\nfiltered\n");
        Files.writeString(dir.toPath().resolve("empty.csv"), "");
        Path nested = Files.createDirectory(dir.toPath().resolve("nested"));
        Files.writeString(nested.resolve("person.csv"), "name\nvadas\n");
        Files.writeString(nested.resolve("person.dat"), "name\nfiltered\n");
        Path excluded = Files.createDirectory(dir.toPath().resolve("excluded"));
        Files.writeString(excluded.resolve("person.csv"), "name\nfiltered\n");

        this.assertScannedFiles(dir, Set.of("person.csv", "nested/person.csv"));
    }

    @Test
    public void testRejectedFileRetainsFixedFilterGuidance() throws Exception {
        File dir = this.folder.newFolder();
        Path rejected = dir.toPath().resolve("person.dat");
        Files.writeString(rejected, "name\nfixture\n");
        ScannableReader reader = this.reader(rejected.toFile());
        try {
            Throwable failure = Assert.assertThrows(LoadException.class, reader::scan);
            Assert.assertContains("Check the path name and file extensions", failure.getMessage());
            Assert.assertContains("At least one file must match the filter", failure.getMessage());
        } finally {
            reader.closeFileSystem(reader.fileSystem());
        }
    }

    private void assertScannedFiles(File dir, Set<String> expected) throws Exception {
        ScannableReader reader = this.reader(dir);
        try {
            List<Readable> files = reader.scan();
            Assert.assertEquals(expected.size(), files.size());
            Assert.assertEquals(expected, files.stream().map(Readable::name).collect(Collectors.toSet()));
            Set<String> descriptions = files.stream().map(Object::toString).collect(Collectors.toSet());
            Assert.assertEquals(expected.size(), descriptions.size());
            for (Readable file : files) {
                Assert.assertContains("file #" + file.diagnosticFileNumber(), file.toString());
                Assert.assertFalse(file.toString().contains(file.name()));
            }
        } finally {
            reader.closeFileSystem(reader.fileSystem());
        }
    }

    private ScannableReader reader(File path) throws IOException {
        return new ScannableReader(this.source(path));
    }

    private HDFSSource source(File path) throws IOException {
        File coreSite = this.folder.newFile();
        Files.writeString(coreSite.toPath(), "<configuration>" +
                          "<property><name>fs.defaultFS</name><value>file:///</value></property>" +
                          "<property><name>fs.file.impl.disable.cache</name><value>true</value></property>" +
                          "</configuration>");
        String json = JsonUtil.toJson(Map.of(
                "type", "HDFS", "path", path.toString(), "core_site_path", coreSite.toString(),
                "file_filter", Map.of("extensions", List.of("csv")),
                "dir_filter", Map.of("exclude_regex", "excluded")));
        return (HDFSSource) JsonUtil.fromJson(json, InputSource.class);
    }

    private static class ScannableReader extends HDFSFileReader {

        private ScannableReader(HDFSSource source) {
            super(source);
        }

        private List<Readable> scan() throws IOException {
            return this.scanReadables();
        }
    }
}
