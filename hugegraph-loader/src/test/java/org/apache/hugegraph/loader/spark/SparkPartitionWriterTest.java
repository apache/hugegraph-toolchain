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

package org.apache.hugegraph.loader.spark;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.ObjectInputStream;
import java.io.ObjectOutputStream;
import java.lang.reflect.Field;
import java.util.ArrayList;
import java.util.List;

import org.apache.hugegraph.loader.executor.LoadOptions;
import org.apache.hugegraph.loader.filter.util.ShortIdConfig;
import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.metrics.LoadDistributeMetrics;
import org.apache.hugegraph.loader.util.JsonUtil;
import org.apache.hugegraph.loader.util.MappingUtil;
import org.apache.spark.ContextCleaner;
import org.apache.spark.SparkContext;
import org.apache.spark.util.AccumulatorContext$;
import org.apache.spark.util.LongAccumulator;
import org.junit.Assert;
import org.junit.Test;

import scala.Option;

public class SparkPartitionWriterTest {

    @Test
    public void testPartitionClosureCanCrossExecutorBoundary() throws Exception {
        LoadOptions options = new LoadOptions();
        options.host = "http://serialization-probe.invalid";
        options.port = 18080;
        options.graph = "serialization_graph";
        options.username = "fixture-user";
        options.password = "fixture-password";
        options.dryRun = true;
        options.shorterIDConfigs.add(new ShortIdConfig.ShortIdConfigConverter()
                                    .convert("person:name:text"));
        String mapping = "{\"version\":\"2.0\",\"structs\":[{\"id\":\"1\","
                         + "\"input\":{\"type\":\"file\",\"format\":\"JSON\","
                         + "\"path\":\"persons.json\",\"header\":[\"name\",\"friend\"]},"
                         + "\"vertices\":[{\"label\":\"person\",\"id\":\"name\"}],"
                         + "\"edges\":[{\"label\":\"knows\",\"source\":[\"name\"],"
                         + "\"target\":[\"friend\"]}]}]}";
        InputStruct struct = MappingUtil.parse(mapping).structs().get(0);
        try (AccumulatorSparkContext sc = newAccumulatorContext()) {
            LoadDistributeMetrics metrics = new LoadDistributeMetrics(struct);
            metrics.init(sc);
            HugeGraphSparkLoader.PartitionWriter writer =
                    new HugeGraphSparkLoader.PartitionWriter(options, struct, metrics);
            ByteArrayOutputStream bytes = new ByteArrayOutputStream();
            try (ObjectOutputStream out = new ObjectOutputStream(bytes)) {
                out.writeObject(writer);
            }
            try (ObjectInputStream in = new ObjectInputStream(
                    new ByteArrayInputStream(bytes.toByteArray()))) {
                Object restored = in.readObject();
                Assert.assertEquals(writer.getClass(), restored.getClass());
                Assert.assertNotSame(writer, restored);
                HugeGraphSparkLoader.PartitionWriter restoredWriter =
                        (HugeGraphSparkLoader.PartitionWriter) restored;
                LoadOptions restoredOptions = JsonUtil.fromJson(restoredWriter.optionsJson,
                                                                LoadOptions.class);
                Assert.assertEquals(options.host, restoredOptions.host);
                Assert.assertEquals(options.port, restoredOptions.port);
                Assert.assertEquals(options.graph, restoredOptions.graph);
                Assert.assertEquals(options.username, restoredOptions.username);
                Assert.assertEquals(options.password, restoredOptions.password);
                Assert.assertTrue(restoredOptions.dryRun);
                Assert.assertEquals(1, restoredOptions.shorterIDConfigs.size());
                ShortIdConfig shortId = restoredOptions.getShortIdConfig("person");
                Assert.assertEquals("name", shortId.getIdFieldName());
                Assert.assertEquals(options.shorterIDConfigs.get(0).getIdFieldType(),
                                    shortId.getIdFieldType());
                InputStruct restoredStruct = JsonUtil.fromJson(restoredWriter.structJson,
                                                               InputStruct.class);
                Assert.assertEquals("person", restoredStruct.vertices().get(0).label());
                Assert.assertEquals("knows", restoredStruct.edges().get(0).label());
                Assert.assertEquals("persons.json", restoredStruct.input().asFileSource().path());
                Assert.assertArrayEquals(new String[]{"name", "friend"},
                                         restoredStruct.input().asFileSource().header());
                Assert.assertNotNull(restoredWriter.loadMetrics);
                Assert.assertNotSame(metrics, restoredWriter.loadMetrics);
                restoredWriter.loadMetrics.plusDisVertexInsertSuccess(
                        restoredStruct.vertices().get(0), 2L);
                restoredWriter.loadMetrics.plusDisEdgeInsertSuccess(
                        restoredStruct.edges().get(0), 3L);
                Assert.assertEquals(Long.valueOf(2L),
                                    restoredWriter.loadMetrics.readVertexInsertSuccess());
                Assert.assertEquals(Long.valueOf(3L),
                                    restoredWriter.loadMetrics.readEdgeInsertSuccess());
                Assert.assertEquals(Long.valueOf(0L), metrics.readVertexInsertSuccess());
                Assert.assertEquals(Long.valueOf(0L), metrics.readEdgeInsertSuccess());
            }
        }
    }

    static AccumulatorSparkContext newAccumulatorContext() throws Exception {
        Class<?> unsafeClass = Class.forName("sun.misc.Unsafe");
        Field field = unsafeClass.getDeclaredField("theUnsafe");
        field.setAccessible(true);
        return (AccumulatorSparkContext) unsafeClass.getMethod("allocateInstance", Class.class)
                                                    .invoke(field.get(null),
                                                            AccumulatorSparkContext.class);
    }

    static final class AccumulatorSparkContext extends SparkContext implements AutoCloseable {

        private List<LongAccumulator> accumulators;

        @Override
        public Option<ContextCleaner> cleaner() {
            return Option.empty();
        }

        @Override
        public LongAccumulator longAccumulator(String name) {
            LongAccumulator accumulator = super.longAccumulator(name);
            if (this.accumulators == null) {
                this.accumulators = new ArrayList<>();
            }
            this.accumulators.add(accumulator);
            return accumulator;
        }

        @Override
        public void close() {
            if (this.accumulators == null) {
                return;
            }
            for (LongAccumulator accumulator : this.accumulators) {
                AccumulatorContext$.MODULE$.remove(accumulator.id());
            }
            this.accumulators.clear();
        }
    }
}
