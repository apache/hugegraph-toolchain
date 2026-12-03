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
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;
import java.util.Base64;
import java.util.List;
import java.util.concurrent.TimeUnit;
import java.util.regex.Pattern;
import java.util.stream.Collectors;

import org.apache.hadoop.conf.Configuration;
import org.apache.hadoop.io.compress.SnappyCodec;
import org.apache.hugegraph.loader.progress.InputItemProgress;
import org.apache.hugegraph.loader.reader.Readable;
import org.apache.hugegraph.loader.reader.file.FileLineFetcher;
import org.apache.hugegraph.loader.reader.line.Line;
import org.apache.hugegraph.loader.source.file.Compression;
import org.apache.hugegraph.loader.source.file.FileSource;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class FileLineFetcherTest {

    private static final String PEOPLE_CSV = "name,age,city\nmarko,29,Beijing\n\"li,nary\",26,\"广,州\"\n";
    // PEOPLE_CSV encoded as UTF-8 and piped through Unix compress -f -c.
    private static final String UNIX_COMPRESS_CSV =
            "H52QbsK0KcMizBmCY9LQyaOgTRg5a96wkJGDhZAyadSkcXNGgQg2aVgElJNHxEQbLESUy/WLRblbnkQoAA==";

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testHeaderlessFileKeepsFirstRowMatchingColumnName()
            throws Exception {
        Path file = Files.createTempFile("headerless-", ".csv");
        Files.write(file, List.of("name", "Carol"));
        FileLineFetcher fetcher = this.fetcher(file, false);
        try {
            Line first = fetcher.fetch();
            Line second = fetcher.fetch();

            Assert.assertEquals("name", first.rawLine());
            Assert.assertEquals("Carol", second.rawLine());
            Assert.assertNull(fetcher.fetch());
        } finally {
            fetcher.closeReader();
            Files.deleteIfExists(file);
        }
    }

    @Test
    public void testPhysicalHeaderSkipsMatchingFirstRow()
            throws Exception {
        Path file = Files.createTempFile("physical-header-", ".csv");
        Files.write(file, List.of("name", "Carol"));
        FileLineFetcher fetcher = this.fetcher(file, true);
        try {
            Line first = fetcher.fetch();

            Assert.assertEquals("Carol", first.rawLine());
            Assert.assertNull(fetcher.fetch());
        } finally {
            fetcher.closeReader();
            Files.deleteIfExists(file);
        }
    }

    @Test
    public void testSnappyRawCompressedCsv() throws Exception {
        Path file = this.folder.newFile("people.snappy").toPath();
        Path output = this.folder.newFile("snappy-test.log").toPath();
        Path java = Path.of(System.getProperty("java.home"), "bin", "java");
        String classpath = System.getProperty("surefire.test.class.path", System.getProperty("java.class.path"));
        // Spark's provided Hadoop client jars take precedence in Surefire and relocate Snappy's JNI classes.
        // Exercise the ordinary Loader's unshaded Hadoop codec in a separate JVM.
        String ordinaryClasspath = Arrays.stream(classpath.split(Pattern.quote(File.pathSeparator)))
                                         .filter(path -> !new File(path).getName()
                                                                       .matches("hadoop-client-(api|runtime)-.+\\.jar"))
                                         .collect(Collectors.joining(File.pathSeparator));
        Process process = new ProcessBuilder(java.toString(), "-Xmx128m", "-cp", ordinaryClasspath,
                                               SnappyRawProcess.class.getName(), file.toString())
                .redirectErrorStream(true).redirectOutput(output.toFile()).start();
        try {
            boolean exited = process.waitFor(30, TimeUnit.SECONDS);
            String log = Files.readString(output);
            Assert.assertTrue("Snappy Raw test process timed out: " + log, exited);
            Assert.assertEquals(log, 0, process.exitValue());
        } finally {
            process.destroyForcibly();
        }
    }

    @Test
    public void testUnixCompressCsv() throws IOException {
        Path file = this.folder.newFile("people.Z").toPath();
        Files.write(file, Base64.getDecoder().decode(UNIX_COMPRESS_CSV));
        assertCompressedCsv(file, Compression.Z);
    }

    private static void assertCompressedCsv(Path file, Compression compression) throws IOException {
        FileSource source = new FileSource();
        source.compression(compression);
        FileLineFetcher fetcher = new FileLineFetcher(source);
        Readable readable = new TestReadable(file);
        fetcher.readHeaderIfNeeded(List.of(readable));
        Assert.assertArrayEquals(new String[]{"name", "age", "city"}, source.header());

        fetcher.openReader(readable);
        try {
            Assert.assertArrayEquals(new Object[]{"marko", "29", "Beijing"}, fetcher.fetch().values());
            Assert.assertArrayEquals(new Object[]{"li,nary", "26", "广,州"}, fetcher.fetch().values());
            Assert.assertNull(fetcher.fetch());
        } finally {
            fetcher.closeReader();
        }
    }

    public static class SnappyRawProcess {

        public static void main(String[] args) throws IOException {
            Path file = Path.of(args[0]);
            SnappyCodec codec = new SnappyCodec();
            codec.setConf(new Configuration());
            try (OutputStream fileStream = Files.newOutputStream(file);
                 OutputStream compressed = codec.createOutputStream(fileStream)) {
                compressed.write(PEOPLE_CSV.getBytes(StandardCharsets.UTF_8));
            }
            assertCompressedCsv(file, Compression.SNAPPY_RAW);
        }
    }

    private FileLineFetcher fetcher(Path path, boolean hasHeader) {
        FileSource source = new FileSource();
        source.header(new String[]{"name"});
        source.hasHeader(hasHeader);
        FileLineFetcher fetcher = new FileLineFetcher(source);
        fetcher.openReader(new TestReadable(path));
        return fetcher;
    }

    private static final class TestReadable implements Readable {

        private final Path path;

        private TestReadable(Path path) {
            this.path = path;
        }

        @Override
        public String name() {
            return this.path.getFileName().toString();
        }

        @Override
        public org.apache.hadoop.fs.Path path() {
            return new org.apache.hadoop.fs.Path(this.path.toString());
        }

        @Override
        public InputStream open() throws IOException {
            return new FileInputStream(this.path.toFile());
        }

        @Override
        public InputItemProgress inputItemProgress() {
            return null;
        }
    }
}
