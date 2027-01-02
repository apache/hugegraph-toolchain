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

import org.apache.hugegraph.loader.failure.FailLoggerTest;
import org.apache.hugegraph.loader.spark.SparkPartitionWriterTest;
import org.apache.hugegraph.loader.spark.SparkRowTest;
import org.junit.runner.RunWith;
import org.junit.runners.Suite;

@RunWith(Suite.class)
@Suite.SuiteClasses({
        LineTest.class,
        VertexPrefilterTest.class,
        FileLineFetcherTest.class,
        FileReaderTest.class,
        GraphReaderTest.class,
        HDFSFileReaderTest.class,
        LoadOptionsTest.class,
        VertexEdgeLimitTest.class,
        LoadContextTest.class,
        LoadMetricsTest.class,
        TaskManagerTest.class,
        SparkPartitionWriterTest.class,
        SparkRowTest.class,
        DateUtilTest.class,
        ParquetUtilTest.class,
        ColumnarResumeTest.class,
        JDBCFetcherTest.class,
        ProtobufRuntimeTest.class,
        FailLoggerTest.class,
        ParquetRuntimeTest.class,
        MappingConverterTest.class,
        LoadProgressTest.class,
        DryRunTest.class,
        CsvResumeTest.class,
        RangesTimerTest.class,
        FlinkSinkSerializationTest.class,
        org.apache.hugegraph.loader.flink.HugeGraphSinkTest.class,
        org.apache.hugegraph.loader.flink.HugeGraphDeserializationTest.class,
        DataTypeUtilTest.class,
        LineParserTest.class,
        LoadMappingTest.class,
        SourceDiagnosticsTest.class,
        BatchInsertRetryTest.class,
        NoRetryHttpClientTest.class,
        FixtureOwnershipTest.class,
        FileSourceTest.class
})
public class UnitTestSuite {
}
