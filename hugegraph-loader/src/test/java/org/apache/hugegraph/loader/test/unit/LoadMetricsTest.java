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

import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.TimeUnit;

import org.apache.hugegraph.loader.mapping.InputStruct;
import org.apache.hugegraph.loader.mapping.LoadMapping;
import org.apache.hugegraph.loader.metrics.LoadMetrics;
import org.apache.hugegraph.loader.metrics.LoadReport;
import org.apache.hugegraph.loader.metrics.LoadSummary;
import org.junit.Assert;
import org.junit.Test;

public class LoadMetricsTest {

    @Test
    public void testParallelReadersKeepExactFinalReadCounts() throws Exception {
        InputStruct shared = new InputStruct(List.of(), List.of());
        shared.id("shared");
        InputStruct separate = new InputStruct(List.of(), List.of());
        separate.id("separate");
        LoadSummary summary = new LoadSummary();
        summary.initMetrics(new LoadMapping(List.of(shared, separate)));
        LoadMetrics metrics = summary.metrics(shared);
        long initialSuccess = Integer.MAX_VALUE;
        long initialFailure = 3L;
        metrics.readSuccess(initialSuccess);
        metrics.readFailure(initialFailure);
        summary.metrics(separate).readSuccess(7L);
        summary.metrics(separate).readFailure(5L);

        int readerCount = 8;
        int readsPerReader = 100_000;
        CountDownLatch ready = new CountDownLatch(readerCount);
        CountDownLatch start = new CountDownLatch(1);
        ExecutorService workers = Executors.newFixedThreadPool(readerCount);
        try {
            List<Future<?>> reads = new ArrayList<>(readerCount);
            for (int reader = 0; reader < readerCount; reader++) {
                reads.add(workers.submit(() -> {
                    ready.countDown();
                    Assert.assertTrue(start.await(10, TimeUnit.SECONDS));
                    for (int read = 0; read < readsPerReader; read++) {
                        metrics.increaseReadSuccess();
                        metrics.plusReadSuccess(2L);
                        metrics.increaseReadFailure();
                    }
                    return null;
                }));
            }
            Assert.assertTrue(ready.await(10, TimeUnit.SECONDS));
            start.countDown();
            for (Future<?> read : reads) {
                read.get(10, TimeUnit.SECONDS);
            }
        } finally {
            workers.shutdownNow();
        }

        long reads = (long) readerCount * readsPerReader;
        long success = initialSuccess + 3 * reads;
        long failure = initialFailure + reads;
        Assert.assertEquals(List.of(success, failure),
                            List.of(metrics.readSuccess(), metrics.readFailure()));

        LoadReport report = LoadReport.collect(summary);
        Assert.assertEquals(success + 7, report.readSuccess());
        Assert.assertEquals(failure + 5, report.readFailure());
        Assert.assertEquals(report.readSuccess(), summary.totalReadSuccess());
        Assert.assertEquals(report.readFailure(), summary.totalReadFailures());
        Assert.assertEquals(report.readSuccess() + report.readFailure(), summary.totalReadLines());
    }
}
