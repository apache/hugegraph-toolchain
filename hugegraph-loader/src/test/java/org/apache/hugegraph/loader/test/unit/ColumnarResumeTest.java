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

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

import org.apache.commons.io.FileUtils;
import org.apache.hadoop.conf.Configuration;
import org.apache.hadoop.hive.ql.exec.vector.VectorizedRowBatch;
import org.apache.hadoop.hive.ql.io.orc.OrcFile;
import org.apache.hadoop.hive.ql.io.orc.Writer;
import org.apache.hadoop.hive.serde2.objectinspector.ObjectInspector;
import org.apache.hadoop.hive.serde2.typeinfo.TypeInfo;
import org.apache.hadoop.hive.serde2.typeinfo.TypeInfoUtils;
import org.apache.hugegraph.loader.builder.SchemaCache;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.executor.LoadContext;
import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.progress.FileItemProgress;
import org.apache.hugegraph.loader.progress.InputProgress;
import org.apache.hugegraph.loader.progress.LoadProgress;
import org.apache.hugegraph.loader.reader.InputReader;
import org.apache.hugegraph.loader.source.InputSource;
import org.apache.hugegraph.loader.testutil.ParquetPeopleFixture;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.parquet.example.data.Group;
import org.apache.parquet.example.data.simple.SimpleGroupFactory;
import org.apache.parquet.hadoop.ParquetFileReader;
import org.apache.parquet.hadoop.ParquetWriter;
import org.apache.parquet.hadoop.example.ExampleParquetWriter;
import org.apache.parquet.hadoop.util.HadoopInputFile;
import org.apache.parquet.schema.MessageType;
import org.apache.parquet.schema.MessageTypeParser;
import org.junit.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class ColumnarResumeTest {

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testResumeOrcBeyondFirstBatch() throws IOException {
        Path input = this.folder.getRoot().toPath().resolve("vertices.orc");
        org.apache.hadoop.fs.Path file = new org.apache.hadoop.fs.Path(input.toUri());
        TypeInfo type = TypeInfoUtils.getTypeInfoFromTypeString("struct<id:string>");
        ObjectInspector inspector = TypeInfoUtils.getStandardJavaObjectInspectorFromTypeInfo(type);
        OrcFile.WriterOptions options = OrcFile.writerOptions(localConfiguration()).inspector(inspector);
        int offset = VectorizedRowBatch.DEFAULT_SIZE + 1;
        List<String> ids = new ArrayList<>();
        try (Writer writer = OrcFile.createWriter(file, options)) {
            for (int row = 0; row < offset + 5; row++) {
                String id = "vertex-" + row;
                ids.add(id);
                writer.addRow(List.of(id));
            }
        }
        this.assertResume(input, "ORC", offset, ids.subList(offset, ids.size()));
        this.assertResume(input, "ORC", ids.size(), List.of());
        this.assertPastEnd(input, "ORC", ids.size() + 1L);
    }

    @Test
    public void testResumeParquetAcrossRowGroups() throws IOException {
        Path input = this.folder.getRoot().toPath().resolve("vertices.parquet");
        org.apache.hadoop.fs.Path file = new org.apache.hadoop.fs.Path(input.toUri());
        Configuration configuration = localConfiguration();
        MessageType schema = MessageTypeParser.parseMessageType("message test { required binary id (UTF8); }");
        SimpleGroupFactory factory = new SimpleGroupFactory(schema);
        List<String> ids = new ArrayList<>();
        try (ParquetWriter<Group> writer = ExampleParquetWriter.builder(file)
                .withConf(configuration).withType(schema).withRowGroupSize(64L)
                .withDictionaryEncoding(false).build()) {
            for (int row = 0; row < 205; row++) {
                String id = "vertex-" + row;
                ids.add(id);
                writer.write(factory.newGroup().append("id", id));
            }
        }
        int offset;
        try (ParquetFileReader reader = ParquetFileReader.open(HadoopInputFile.fromPath(file, configuration))) {
            Assert.assertTrue("Fixture must have multiple row groups", reader.getRowGroups().size() > 1);
            offset = Math.toIntExact(reader.getRowGroups().get(0).getRowCount() + 1);
            Assert.assertTrue("Checkpoint must leave later rows unread", offset < ids.size());
        }
        this.assertResume(input, "PARQUET", offset, ids.subList(offset, ids.size()));
        this.assertResume(input, "PARQUET", ids.size(), List.of());
    }

    @Test
    public void testResumeGeneratedSnappyParquetFixture() throws IOException {
        Path input = this.folder.getRoot().toPath().resolve(ParquetPeopleFixture.FILE_NAME);
        ParquetPeopleFixture.write(input);
        List<String> names = ParquetPeopleFixture.PEOPLE.stream().map(ParquetPeopleFixture.Person::name).toList();

        this.assertResume(input, "PARQUET", 2, names.subList(2, names.size()));
        this.assertPastEnd(input, "PARQUET", names.size() + 1L);
    }

    private void assertPastEnd(Path file, String compression, long offset) throws IOException {
        try {
            this.assertResume(file, compression, offset, List.of());
            Assert.fail("Expected a checkpoint beyond EOF to be rejected");
        } catch (LoadException error) {
            Assert.assertTrue(error.getMessage().contains("past the end of"));
        }
    }

    private void assertResume(Path file, String compression, long offset, List<String> expected) throws IOException {
        InputSource source = JsonUtil.fromJson(JsonUtil.toJson(Map.of(
                "type", "file", "path", file.toString(), "format", "CSV",
                "compression", compression)), InputSource.class);
        source.check();
        InputStruct struct = new InputStruct(null, null);
        struct.id("people");
        struct.input(source);

        LoadOptions options = new LoadOptions();
        options.file = this.folder.newFolder().toPath().resolve("mapping.json").toString();
        options.incrementalMode = true;
        String name = file.getFileName().toString();
        this.seedProgress(options, struct, file, offset);

        LoadContext context = LoadContext.forOffline(options, new SchemaCache(List.of(), List.of(), List.of()));
        try (InputReader parent = InputReader.create(source)) {
            Assert.assertEquals(offset, context.oldProgress().get(struct.id()).loadingItem(name).offset());
            List<InputReader> readers = parent.split();
            Assert.assertEquals(1, readers.size());
            try (InputReader reader = readers.get(0)) {
                reader.init(context, struct);
                List<String> actual = new ArrayList<>();
                while (reader.hasNext()) {
                    actual.add(reader.next().values()[0].toString());
                }
                reader.confirmOffset();
                context.newProgress().markLoaded(struct, reader, true);
                Assert.assertEquals(expected, actual);
                InputProgress progress = context.newProgress().get(struct.id());
                Assert.assertTrue(progress.loadingItems().isEmpty());
                Assert.assertEquals(offset + expected.size(), progress.loadedItem(name).offset());
            }
        } finally {
            context.close(false);
        }
    }

    private void seedProgress(LoadOptions options, InputStruct struct, Path file, long offset) throws IOException {
        String name = file.getFileName().toString();
        String checksum = String.valueOf(FileUtils.checksumCRC32(file.toFile()));
        FileItemProgress item = new FileItemProgress(name, file.toFile().lastModified(), checksum, offset);
        LoadProgress progress = new LoadProgress();
        progress.addStruct(struct).addLoadingItem(name, item);
        Path checkpoint = Path.of(LoadProgress.format(options, "2000-01-01"));
        Files.createDirectories(checkpoint.getParent());
        Files.writeString(checkpoint, JsonUtil.toJson(progress));
    }

    private static Configuration localConfiguration() {
        Configuration configuration = new Configuration();
        configuration.set("fs.file.impl", "org.apache.hadoop.fs.RawLocalFileSystem");
        return configuration;
    }
}
