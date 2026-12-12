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

package org.apache.hugegraph.loader.testutil;

import java.io.IOException;
import java.nio.file.Path;
import java.util.List;

import org.apache.hadoop.conf.Configuration;
import org.apache.parquet.example.data.Group;
import org.apache.parquet.example.data.simple.SimpleGroupFactory;
import org.apache.parquet.hadoop.ParquetWriter;
import org.apache.parquet.hadoop.example.ExampleParquetWriter;
import org.apache.parquet.hadoop.metadata.CompressionCodecName;
import org.apache.parquet.schema.MessageType;
import org.apache.parquet.schema.MessageTypeParser;

public final class ParquetPeopleFixture {

    public static final String FILE_NAME = "vertex_person.parquet";

    public static final List<Person> PEOPLE = List.of(
            new Person("marko", 28, List.of("Beijing", "Shanghai")),
            new Person("vadas", 27, List.of("Hongkong")),
            new Person("josh", 18, List.of("Beijing")),
            new Person("peter", 35, List.of("Shanghai")),
            new Person("linary", 26, List.of("Wuhan")));

    private ParquetPeopleFixture() {
    }

    public static void write(Path file) throws IOException {
        Configuration conf = new Configuration();
        conf.set("fs.file.impl", "org.apache.hadoop.fs.RawLocalFileSystem");
        MessageType schema = MessageTypeParser.parseMessageType(
                "message people { required binary name (UTF8); required int32 age; required binary city (UTF8); }");
        SimpleGroupFactory factory = new SimpleGroupFactory(schema);
        try (ParquetWriter<Group> writer = ExampleParquetWriter
                .builder(new org.apache.hadoop.fs.Path(file.toUri()))
                .withConf(conf).withType(schema).withCompressionCodec(CompressionCodecName.SNAPPY).build()) {
            for (Person person : PEOPLE) {
                writer.write(factory.newGroup().append("name", person.name())
                                    .append("age", person.age()).append("city", person.cityField()));
            }
        }
    }

    public record Person(String name, int age, List<String> cities) {

        public String cityField() {
            return "[" + String.join(";", this.cities) + "]";
        }
    }
}
