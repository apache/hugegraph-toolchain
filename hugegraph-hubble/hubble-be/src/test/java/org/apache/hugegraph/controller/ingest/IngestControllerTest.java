/*
 *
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

package org.apache.hugegraph.controller.ingest;

import java.io.File;
import java.lang.reflect.Field;
import java.nio.ByteBuffer;
import java.nio.channels.SeekableByteChannel;
import java.nio.charset.Charset;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardOpenOption;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.stream.IntStream;

import com.baomidou.mybatisplus.extension.plugins.pagination.Page;
import jakarta.servlet.http.HttpServletRequest;

import org.junit.After;
import org.junit.Assume;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mockito.ArgumentCaptor;
import org.mockito.Mockito;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.ResultActions;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;
import org.springframework.web.context.request.RequestContextHolder;
import org.springframework.web.context.request.ServletRequestAttributes;

import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.common.Response;
import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.config.ProxyServletConfiguration;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.enums.FileMappingStatus;
import org.apache.hugegraph.entity.enums.JobStatus;
import org.apache.hugegraph.entity.enums.LoadStatus;
import org.apache.hugegraph.entity.GraphConnection;
import org.apache.hugegraph.entity.load.Datasource;
import org.apache.hugegraph.entity.load.FileSetting;
import org.apache.hugegraph.entity.load.FileMapping;
import org.apache.hugegraph.entity.load.JobManager;
import org.apache.hugegraph.entity.load.LoadTask;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.ForbiddenException;
import org.apache.hugegraph.handler.CustomInterceptor;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.handler.ResponseAdvisor;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.auth.AuthModeService;
import org.apache.hugegraph.service.load.DatasourceService;
import org.apache.hugegraph.service.load.FileMappingService;
import org.apache.hugegraph.service.load.JobManagerService;
import org.apache.hugegraph.service.load.LoadTaskService;
import org.apache.hugegraph.service.space.GraphSpaceService;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.PageUtil;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

public class IngestControllerTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @After
    public void tearDown() {
        RequestContextHolder.resetRequestAttributes();
    }

    @Test
    public void testCreateFileTaskSavesMappingAndStartsLoader()
           throws Exception {
        Path dataFile = this.temporary.getRoot().toPath().resolve("data.csv");
        byte[] row = "marko\n".getBytes(StandardCharsets.UTF_8);
        Files.write(dataFile, row);
        this.verifyFileTask(dataFile, row.length, 1L);
    }

    @Test(timeout = 30000)
    public void testCreateFileTaskSavesMetadataForFileLargerThanTwoGiB()
           throws Exception {
        String fixtureFlag = "hubble.test.largeFileFixture";
        Assume.assumeTrue("Enable with -D" + fixtureFlag + "=true on a sparse filesystem",
                          Boolean.getBoolean(fixtureFlag));
        Path dataFile = this.temporary.getRoot().toPath().resolve("data.csv");
        byte[] first = "marko\n".getBytes(StandardCharsets.UTF_8);
        byte[] last = "vadas\n".getBytes(StandardCharsets.UTF_8);
        long offset = 1L << 31;
        try (SeekableByteChannel file = Files.newByteChannel(dataFile, StandardOpenOption.CREATE_NEW,
                                                             StandardOpenOption.WRITE,
                                                             StandardOpenOption.SPARSE)) {
            file.write(ByteBuffer.wrap(first));
            file.position(offset);
            file.write(ByteBuffer.wrap(last));
        }
        this.verifyFileTask(dataFile, offset + last.length, 2L);
    }

    private void verifyFileTask(Path dataFile, long expectedSize, long expectedLines)
            throws Exception {
        TestIngestController controller = new TestIngestController();
        HugeConfig config = this.mockConfig(dataFile.getParent());
        DatasourceService datasourceService = Mockito.mock(DatasourceService.class);
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        FileMappingService fileMappingService = Mockito.mock(FileMappingService.class);
        LoadTaskService loadTaskService = Mockito.mock(LoadTaskService.class);
        this.setField(controller, "config", config);
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "jobManagerService", jobService);
        this.setField(controller, "fileMappingService", fileMappingService);
        this.setField(controller, "loadTaskService", loadTaskService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        datasource.setDatasourceName("local");
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", "CSV");
        datasourceConfig.put("header", Collections.singletonList("name"));
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());
        Mockito.when(jobService.createIngestTask(
                Mockito.any(JobManager.class), Mockito.any(FileMapping.class),
                Mockito.any(GraphConnection.class), Mockito.any(HugeClient.class)))
               .thenAnswer(invocation -> {
                   JobManager job = invocation.getArgument(0);
                   FileMapping mapping = invocation.getArgument(1);
                   job.setId(7);
                   mapping.setJobId(7);
                   mapping.setId(8);
                   return LoadTask.builder().id(9).build();
               });
        this.bindRequestSession("alice");

        Response response = controller.createTask(this.request(dataFile));

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        ArgumentCaptor<JobManager> jobCaptor =
                ArgumentCaptor.forClass(JobManager.class);
        ArgumentCaptor<FileMapping> mappingCaptor =
                ArgumentCaptor.forClass(FileMapping.class);
        Mockito.verify(jobService).createIngestTask(
                jobCaptor.capture(), mappingCaptor.capture(),
                Mockito.any(GraphConnection.class), Mockito.any(HugeClient.class));
        FileMapping mapping = mappingCaptor.getValue();
        Assert.assertEquals(7, mapping.getJobId().intValue());
        Assert.assertEquals(FileMappingStatus.COMPLETED,
                            mapping.getFileStatus());
        Assert.assertEquals(expectedSize, mapping.getTotalSize());
        Assert.assertEquals(expectedLines, mapping.getTotalLines());
        Assert.assertEquals(Collections.singletonList("name"),
                            mapping.getFileSetting().getColumnNames());
        Assert.assertFalse(mapping.getFileSetting().isHasHeader());
        Assert.assertEquals(Collections.singletonList("name"),
                            mapping.getVertexMappings().iterator().next()
                                   .getIdFields());
        JobManager job = jobCaptor.getValue();
        Assert.assertEquals(JobStatus.LOADING, job.getJobStatus());
        Assert.assertEquals(expectedSize, job.getJobSize());
    }

    @Test
    public void testDatasourceSchemaUsesPhysicalHeaderWhenNamesOmitted()
           throws Exception {
        Path uploadRoot = Files.createTempDirectory("hubble-ingest-schema");
        Path dataFile = uploadRoot.resolve("data.csv");
        Files.write(dataFile, List.of("name", "Carol"));

        IngestController controller = new IngestController();
        DatasourceService datasourceService =
                Mockito.mock(DatasourceService.class);
        FileMappingService fileMappingService =
                Mockito.mock(FileMappingService.class);
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", "CSV");
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());

        Response response = controller.datasourceSchema(1);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        Assert.assertEquals(Collections.singletonList("name"),
                            response.getData());
    }

    @Test
    public void testDatasourceSchemaUsesConfiguredEncodingAndCsvQuoting() throws Exception {
        Path dataFile = Files.createTempFile("hubble-ingest-schema", ".csv");
        try {
            Files.writeString(dataFile, "\"姓名,别名\",城市\n李明,北京\n", Charset.forName("GB18030"));
            IngestController controller = new IngestController();
            DatasourceService datasourceService = Mockito.mock(DatasourceService.class);
            FileMappingService fileMappingService = Mockito.mock(FileMappingService.class);
            this.setField(controller, "datasourceService", datasourceService);
            this.setField(controller, "fileMappingService", fileMappingService);
            Datasource datasource = new Datasource();
            datasource.setDatasourceConfig(Map.of("type", "FILE", "path", dataFile.toString(),
                                                 "format", "CSV", "charset", "GB18030"));
            Mockito.when(datasourceService.get(1)).thenReturn(datasource);
            Mockito.when(fileMappingService.requirePathUnderUploadRoot(dataFile.toString()))
                   .thenReturn(dataFile.toFile());

            Response response = controller.datasourceSchema(1);

            Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
            Assert.assertEquals(List.of("姓名,别名", "城市"), response.getData());
        } finally {
            Files.deleteIfExists(dataFile);
        }
    }

    @Test
    public void testDatasourceSchemaUsesJsonObjectKeys()
           throws Exception {
        Path uploadRoot = Files.createTempDirectory("hubble-ingest-json-schema");
        Path dataFile = uploadRoot.resolve("data.json");
        Files.write(dataFile,
                    Collections.singletonList("{\"name\":\"Carol\",\"age\":1}"));

        IngestController controller = new IngestController();
        DatasourceService datasourceService =
                Mockito.mock(DatasourceService.class);
        FileMappingService fileMappingService =
                Mockito.mock(FileMappingService.class);
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", "JSON");
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());

        Response response = controller.datasourceSchema(1);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        Assert.assertEquals(List.of("name", "age"), response.getData());
    }

    @Test
    public void testDatasourceSchemaDoesNotEchoMalformedJson()
           throws Exception {
        Path uploadRoot = Files.createTempDirectory("hubble-ingest-bad-json");
        Path dataFile = uploadRoot.resolve("data.json");
        String canary = "private-json-canary";
        Files.write(dataFile, Collections.singletonList(
                "{\"password\":\"" + canary + "\""));

        IngestController controller = new IngestController();
        DatasourceService datasourceService =
                Mockito.mock(DatasourceService.class);
        FileMappingService fileMappingService =
                Mockito.mock(FileMappingService.class);
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", "JSON");
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());

        try {
            controller.datasourceSchema(1);
            Assert.fail("Expected malformed JSON to be rejected");
        } catch (Exception e) {
            Assert.assertFalse(e.toString().contains(canary));
        }
    }

    @Test
    public void testCreateFileTaskMarksDetectedHeaderAsPhysical()
           throws Exception {
        FileSetting setting = this.captureFileSetting(
                List.of("name", "Carol"), "CSV");

        Assert.assertTrue(setting.isHasHeader());
        Assert.assertEquals(Collections.singletonList("name"),
                            setting.getColumnNames());
    }

    @Test
    public void testCreateJsonFileTaskDoesNotMarkPhysicalHeader()
           throws Exception {
        FileSetting setting = this.captureFileSetting(
                Collections.singletonList("{\"name\":\"Carol\"}"), "JSON");

        Assert.assertFalse(setting.isHasHeader());
        Assert.assertEquals(Collections.singletonList("name"),
                            setting.getColumnNames());
    }

    @Test
    public void testCreateFileTaskRejectsEmptyMappingBeforePersistence()
           throws Exception {
        Path uploadRoot = Files.createTempDirectory("hubble-ingest-empty");
        Path dataFile = uploadRoot.resolve("data.csv");
        Files.write(dataFile, Collections.singletonList("marko"));

        TestIngestController controller = new TestIngestController();
        DatasourceService datasourceService = Mockito.mock(DatasourceService.class);
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        FileMappingService fileMappingService = Mockito.mock(FileMappingService.class);
        this.setField(controller, "config", this.mockConfig(uploadRoot));
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "jobManagerService", jobService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", "CSV");
        datasourceConfig.put("header", Collections.singletonList("name"));
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());

        IngestController.IngestTaskRequest request = this.request(dataFile);
        IngestController.IngestStruct struct =
                request.ingestionMapping.structs.get(0);
        struct.vertices = Collections.emptyList();

        Assert.assertThrows(ExternalException.class, () -> {
            controller.createTask(request);
        });
        Mockito.verify(jobService, Mockito.never()).createIngestTask(
                Mockito.any(), Mockito.any(), Mockito.any(), Mockito.any());
    }

    @Test
    public void testOrdinaryAuthenticatedUserCanCreateDatasource()
            throws Exception {
        IngestController controller = new IngestController();
        DatasourceService datasourceService =
                Mockito.mock(DatasourceService.class);
        this.setField(controller, "datasourceService", datasourceService);
        Datasource datasource = new Datasource();
        datasource.setDatasourceName("alice-file");
        datasource.setCreator("forged");
        Mockito.doAnswer(invocation -> {
            invocation.getArgument(0, Datasource.class).setId(1);
            return null;
        }).when(datasourceService).save(Mockito.any(Datasource.class));
        this.bindRequestSession("alice");

        Response response = controller.datasourceCreate(datasource);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        Mockito.verify(datasourceService).save(datasource);
        Assert.assertEquals("alice", datasource.getCreator());
    }

    @Test
    public void testAnonymousDatasourceDoesNotTrustSubmittedOrStaleCreator()
            throws Exception {
        IngestController controller = new IngestController();
        DatasourceService datasources = Mockito.mock(DatasourceService.class);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        this.setField(controller, "datasourceService", datasources);
        this.setField(controller, "authMode", authMode);
        this.bindRequestSession("stale-user");
        Datasource datasource = new Datasource();
        datasource.setCreator("forged");
        Mockito.doAnswer(invocation -> {
            invocation.getArgument(0, Datasource.class).setId(1);
            return null;
        }).when(datasources).save(Mockito.any(Datasource.class));

        controller.datasourceCreate(datasource);

        Assert.assertEquals("", datasource.getCreator());
        Mockito.verify(datasources).save(datasource);
    }

    @Test
    public void testProxyServletSkipsPlaceholderTarget() throws Exception {
        ProxyServletConfiguration proxy = new ProxyServletConfiguration();
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PROXY_SERVLET_URL))
               .thenReturn("/api/v1.3/ingest/*");
        Mockito.when(config.get(HubbleOptions.PROXY_TARGET_URL))
               .thenReturn("WhatURLAtHere");
        this.setField(proxy, "config", config);

        Assert.assertNull(proxy.servletRegistrationBean());
    }

    @Test
    public void testJobListRateDoesNotBecomeInfinityForSubSecondTask()
           throws Exception {
        TestIngestController controller = new TestIngestController();
        LoadTaskService loadTaskService = Mockito.mock(LoadTaskService.class);
        JobManagerService jobManagerService =
                Mockito.mock(JobManagerService.class);
        this.setField(controller, "loadTaskService", loadTaskService);
        this.setField(controller, "jobManagerService", jobManagerService);
        Mockito.when(jobManagerService.get(7))
               .thenReturn(JobManager.builder()
                                     .graphSpace("DEFAULT")
                                     .graph("hugegraph")
                                     .build());

        LoadTask task = LoadTask.builder()
                                .id(9)
                                .jobId(7)
                                .status(LoadStatus.SUCCEED)
                                .fileReadLines(3L)
                                .confirmedVertexWrites(2L)
                                .confirmedEdgeWrites(0L)
                                .lastDuration(63L)
                                .currDuration(0L)
                                .build();
        Page<LoadTask> page = new Page<>(1, 10, 1);
        page.setRecords(Collections.singletonList(task));
        Mockito.when(loadTaskService.pageByJob("DEFAULT", "hugegraph", 7, 1, 10)).thenReturn(page);

        Response response = controller.jobList(7, 1, 10);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        @SuppressWarnings("unchecked")
        Map<String, Object> data = (Map<String, Object>) response.getData();
        @SuppressWarnings("unchecked")
        List<IngestController.JobVO> records =
                (List<IngestController.JobVO>) data.get("records");
        IngestController.JobMetricsVO metrics = records.get(0).jobMetrics;
        Assert.assertEquals(3, (int) metrics.avgRate);
        Assert.assertEquals(0, (int) metrics.curRate);
        Assert.assertEquals(63L, metrics.totalTime);
        Assert.assertEquals(Long.valueOf(2L), metrics.confirmedVertexWrites);
        Assert.assertEquals(Long.valueOf(0L), metrics.confirmedEdgeWrites);
        Assert.assertEquals("", records.get(0).jobMessage);
    }

    @Test
    public void testFailureSummaryOmitsDataRowsAndBoundsLongDiagnostics() throws Exception {
        Path dir = this.temporary.newFolder().toPath();
        FileMapping mapping = FileMapping.builder().path(dir.resolve("input.csv").toString()).build();
        Path error = Files.createDirectories(dir.resolve("mapping/failure-data")).resolve("input.error");
        LoadTaskService service = new LoadTaskService();
        String contents = "#### PARSE ERROR: bad field\nrejected,row";
        Files.writeString(error, contents);
        Assert.assertEquals("#### PARSE ERROR: bad field", service.failureSummary(mapping));
        Assert.assertEquals(contents, service.readLoadFailedReason(mapping));
        Files.writeString(error, "x".repeat(2001));
        Assert.assertEquals("x".repeat(2000) + "...", service.failureSummary(mapping));
        Files.writeString(error, "x".repeat(1999) + "\uD83D\uDE00");
        Assert.assertEquals("x".repeat(1999) + "...", service.failureSummary(mapping));

        mapping.setFileSetting(FileSetting.builder().charset("GBK").build());
        Files.writeString(error, "#### PARSE ERROR: 格式错误\n数据行", Charset.forName("GBK"));
        Assert.assertEquals("#### PARSE ERROR: 格式错误", service.failureSummary(mapping));
    }

    @Test
    public void testJobListPopulatesFailureMessageForFailedTask() throws Exception {
        TestIngestController controller = new TestIngestController();
        JobManagerService jobManagerService = Mockito.mock(JobManagerService.class);
        LoadTaskService loadTaskService = Mockito.mock(LoadTaskService.class);
        FileMappingService fileMappingService = Mockito.mock(FileMappingService.class);
        this.setField(controller, "jobManagerService", jobManagerService);
        this.setField(controller, "loadTaskService", loadTaskService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Mockito.when(jobManagerService.get(7))
               .thenReturn(JobManager.builder()
                                     .graphSpace("DEFAULT")
                                     .graph("hugegraph")
                                     .build());

        LoadTask failed = LoadTask.builder()
                                  .id(10)
                                  .jobId(7)
                                  .fileId(3)
                                  .status(LoadStatus.FAILED)
                                  .fileReadLines(4L)
                                  .lastDuration(100L)
                                  .currDuration(0L)
                                  .build();
        LoadTask missing = LoadTask.builder()
                                   .id(11)
                                   .jobId(7)
                                   .fileId(4)
                                   .status(LoadStatus.FAILED)
                                   .fileReadLines(2L)
                                   .lastDuration(50L)
                                   .currDuration(0L)
                                   .build();
        Page<LoadTask> page = new Page<>(1, 10, 2);
        page.setRecords(List.of(failed, missing));
        Mockito.when(loadTaskService.pageByJob("DEFAULT", "hugegraph", 7, 1, 10))
               .thenReturn(page);
        FileMapping mapping = FileMapping.builder().id(3).build();
        Mockito.when(fileMappingService.get("DEFAULT", "hugegraph", 7, 3))
               .thenReturn(mapping);
        Mockito.when(loadTaskService.failureSummary(mapping))
               .thenReturn("#### INSERT ERROR: bad row");
        Mockito.when(loadTaskService.failureSummary(null))
               .thenCallRealMethod();

        Response response = controller.jobList(7, 1, 10);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        @SuppressWarnings("unchecked")
        Map<String, Object> data = (Map<String, Object>) response.getData();
        @SuppressWarnings("unchecked")
        List<IngestController.JobVO> records =
                (List<IngestController.JobVO>) data.get("records");
        Assert.assertEquals("#### INSERT ERROR: bad row", records.get(0).jobMessage);
        Assert.assertEquals(LoadTaskService.NO_ERROR_FILE_REASON, records.get(1).jobMessage);
    }

    @Test
    public void testJobListReturnsAllWithPageSizeSentinel() throws Exception {
        TestIngestController controller = new TestIngestController();
        MockMvc mvc = this.jobListMvc(controller, this.jobTasks(3));

        this.jobList(mvc, 2, -1)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.current").value(2))
            .andExpect(jsonPath("$.data.total").value(3))
            .andExpect(jsonPath("$.data.size").value(3))
            .andExpect(jsonPath("$.data.records.length()").value(3))
            .andExpect(jsonPath("$.data.records[0].job_id").value(3))
            .andExpect(jsonPath("$.data.records[2].job_id").value(1));
        Assert.assertEquals("visible", controller.checkedGraphSpace);
    }

    @Test
    public void testJobListPaginatesThroughMaximumPageSizeAndLargePageNumbers()
            throws Exception {
        int max = PageUtil.MAX_PAGE_SIZE;
        MockMvc mvc = this.jobListMvc(new TestIngestController(), this.jobTasks(max + 1));

        this.jobList(mvc, 2, 2)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.current").value(2))
            .andExpect(jsonPath("$.data.total").value(max + 1))
            .andExpect(jsonPath("$.data.size").value(2))
            .andExpect(jsonPath("$.data.records.length()").value(2))
            .andExpect(jsonPath("$.data.records[0].job_id").value(max - 1))
            .andExpect(jsonPath("$.data.records[1].job_id").value(max - 2));
        this.jobList(mvc, 1, max)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.size").value(max))
            .andExpect(jsonPath("$.data.records.length()").value(max))
            .andExpect(jsonPath("$.data.records[" + (max - 1) + "].job_id").value(2));
        this.jobList(mvc, 2, max)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.records.length()").value(1))
            .andExpect(jsonPath("$.data.records[0].job_id").value(1));
        this.jobList(mvc, Integer.MAX_VALUE, max)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.current").value(Integer.MAX_VALUE))
            .andExpect(jsonPath("$.data.total").value(max + 1))
            .andExpect(jsonPath("$.data.size").value(max))
            .andExpect(jsonPath("$.data.records").isEmpty());
    }

    @Test
    public void testJobListKeepsEmptyPageMetadataAndRejectsInvalidArguments()
            throws Exception {
        LoadTaskService tasks = this.jobTasks(0);
        MockMvc mvc = this.jobListMvc(new TestIngestController(), tasks);

        this.jobList(mvc, 1, 10)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.current").value(1))
            .andExpect(jsonPath("$.data.total").value(0))
            .andExpect(jsonPath("$.data.size").value(10))
            .andExpect(jsonPath("$.data.records").isEmpty());
        this.jobList(mvc, 1, -1)
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.data.current").value(1))
            .andExpect(jsonPath("$.data.total").value(0))
            .andExpect(jsonPath("$.data.size").value(0))
            .andExpect(jsonPath("$.data.records").isEmpty());
        this.jobList(mvc, 0, 10).andExpect(status().isBadRequest());
        this.jobList(mvc, 1, -2).andExpect(status().isBadRequest());
        this.jobList(mvc, 1, 0).andExpect(status().isBadRequest());
        this.jobList(mvc, 1, PageUtil.MAX_PAGE_SIZE + 1).andExpect(status().isBadRequest());
        Mockito.verify(tasks).pageByJob("visible", "hugegraph", 7, 1, 10);
        Mockito.verify(tasks).pageByJob("visible", "hugegraph", 7, 1, -1);
        Mockito.verifyNoMoreInteractions(tasks);
    }

    @Test
    public void testJobListRejectsUnauthorizedOrMissingJobBeforeQueryingTasks()
            throws Exception {
        TestIngestController controller = new TestIngestController() {
            @Override
            protected void requireGraphSpaceAccess(HugeClient client, String graphSpace) {
                throw new ForbiddenException("Graph space is not visible");
            }
        };
        LoadTaskService tasks = Mockito.mock(LoadTaskService.class);
        MockMvc mvc = this.jobListMvc(controller, tasks);

        this.jobList(mvc, 1, -1).andExpect(status().isForbidden());
        mvc.perform(get(Constant.API_VERSION + "ingest/jobs/list").param("taskid", "8"))
           .andExpect(status().isNotFound());
        Mockito.verifyNoInteractions(tasks);
    }

    private LoadTaskService jobTasks(int count) {
        LoadTaskService tasks = Mockito.mock(LoadTaskService.class);
        List<LoadTask> records = IntStream.iterate(count, id -> id - 1)
                                          .limit(count)
                                          .mapToObj(id -> LoadTask.builder()
                                                                  .id(id)
                                                                  .jobId(7)
                                                                  .status(LoadStatus.SUCCEED)
                                                                  .lastDuration(0L)
                                                                  .currDuration(0L)
                                                                  .build())
                                          .toList();
        Mockito.when(tasks.pageByJob(Mockito.eq("visible"), Mockito.eq("hugegraph"), Mockito.eq(7),
                                     Mockito.anyInt(), Mockito.anyInt()))
               .thenAnswer(call -> PageUtil.page(records, call.getArgument(3), call.getArgument(4)));
        return tasks;
    }

    private MockMvc jobListMvc(TestIngestController controller, LoadTaskService tasks)
            throws Exception {
        JobManagerService jobs = Mockito.mock(JobManagerService.class);
        Mockito.when(jobs.get(7))
               .thenReturn(JobManager.builder().graphSpace("visible").graph("hugegraph").build());
        this.setField(controller, "jobManagerService", jobs);
        this.setField(controller, "loadTaskService", tasks);
        ExceptionAdvisor exceptions = new ExceptionAdvisor();
        this.setField(exceptions, "messageSourceHandler", Mockito.mock(MessageSourceHandler.class));

        return MockMvcBuilders.standaloneSetup(controller)
                              .addInterceptors(new CustomInterceptor() {
                                  @Override
                                  public void setHugeClientToRequest(HttpServletRequest request) {
                                      // Supply the client through TestIngestController.
                                  }
                              })
                              .setControllerAdvice(exceptions, new ResponseAdvisor())
                              .build();
    }

    private ResultActions jobList(MockMvc mvc, int page, int size) throws Exception {
        return mvc.perform(get(Constant.API_VERSION + "ingest/jobs/list")
                           .param("taskid", "7")
                           .param("page_no", Integer.toString(page))
                           .param("page_size", Integer.toString(size)));
    }

    @Test
    public void testTaskListFiltersProtectedGraphSpacesInAnonymousMode()
           throws Exception {
        TestIngestController controller = new TestIngestController();
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.PD_ENABLED))
               .thenReturn(true);
        AuthModeService authMode = Mockito.mock(AuthModeService.class);
        Mockito.when(authMode.anonymous()).thenReturn(true);
        GraphSpaceService graphSpaces = Mockito.mock(GraphSpaceService.class);
        JobManagerService jobs = Mockito.mock(JobManagerService.class);
        LoadTaskService loadTasks = Mockito.mock(LoadTaskService.class);
        JobManager visible = JobManager.builder()
                                       .id(1)
                                       .jobName("visible")
                                       .graphSpace("public")
                                       .graph("graph")
                                       .jobStatus(JobStatus.DEFAULT)
                                       .build();
        com.baomidou.mybatisplus.extension.plugins.pagination.Page<
                JobManager> visiblePage =
                new com.baomidou.mybatisplus.extension.plugins.pagination.Page<>(
                        1, 10, 1);
        visiblePage.setRecords(Collections.singletonList(visible));
        Mockito.when(jobs.listByGraphSpaces(
                Collections.singleton("public"), 1, 10, ""))
               .thenReturn(visiblePage);
        Mockito.when(graphSpaces.listAnonymous(Mockito.any()))
               .thenReturn(Collections.singletonList("public"));
        this.setField(controller, "config", config);
        this.setField(controller, "authMode", authMode);
        this.setField(controller, "graphSpaceAccessService", graphSpaces);
        this.setField(controller, "jobManagerService", jobs);
        this.setField(controller, "loadTaskService", loadTasks);

        Response response = controller.taskList("", 1, 10);

        @SuppressWarnings("unchecked")
        com.baomidou.mybatisplus.core.metadata.IPage<
                IngestController.TaskVO> page =
                (com.baomidou.mybatisplus.core.metadata.IPage<
                        IngestController.TaskVO>)
                response.getData();
        Assert.assertEquals(1L, page.getTotal());
        @SuppressWarnings("unchecked")
        Map<String, Object> option = (Map<String, Object>)
                                     page.getRecords().get(0).ingestionOption;
        Assert.assertEquals("public", option.get("graphspace"));
        Mockito.verify(loadTasks).taskListByJob(1);
        Mockito.verify(jobs).listByGraphSpaces(
                Collections.singleton("public"), 1, 10, "");
    }

    @Test
    public void testTaskDetailValidatesOwningGraphSpace() throws Exception {
        TestIngestController controller = new TestIngestController();
        JobManagerService jobs = Mockito.mock(JobManagerService.class);
        JobManager job = JobManager.builder()
                                   .id(7)
                                   .graphSpace("protected")
                                   .graph("graph")
                                   .build();
        Mockito.when(jobs.get(7)).thenReturn(job);
        this.setField(controller, "jobManagerService", jobs);

        Response response = controller.taskDetail(7);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        Assert.assertEquals("protected", controller.checkedGraphSpace);
    }

    @Test
    public void testJobDetailValidatesParentGraphSpace() throws Exception {
        TestIngestController controller = new TestIngestController();
        JobManagerService jobs = Mockito.mock(JobManagerService.class);
        LoadTaskService loadTasks = Mockito.mock(LoadTaskService.class);
        LoadTask task = LoadTask.builder().id(9).jobId(7).build();
        Mockito.when(loadTasks.get(9)).thenReturn(task);
        Mockito.when(jobs.get(7))
               .thenReturn(JobManager.builder()
                                     .id(7)
                                     .graphSpace("protected")
                                     .graph("graph")
                                     .build());
        this.setField(controller, "jobManagerService", jobs);
        this.setField(controller, "loadTaskService", loadTasks);

        Response response = controller.jobDetail(9);

        Assert.assertEquals(Constant.STATUS_OK, response.getStatus());
        Assert.assertEquals("protected", controller.checkedGraphSpace);
    }

    private IngestController.IngestTaskRequest request(Path dataFile) {
        IngestController.IngestTaskRequest request =
                new IngestController.IngestTaskRequest();
        request.taskName = "load-person";
        request.datasourceId = 1;
        request.taskScheduleType = "ONCE";
        request.ingestionOption = new IngestController.IngestionOption();
        request.ingestionOption.graphspace = "DEFAULT";
        request.ingestionOption.graph = "hugegraph";
        request.ingestionMapping = new IngestController.IngestionMapping();
        IngestController.IngestStruct struct =
                new IngestController.IngestStruct();
        struct.input = new HashMap<>();
        struct.input.put("path", dataFile.toString());
        struct.input.put("header", Collections.singletonList("name"));
        Map<String, Object> vertex = new HashMap<>();
        vertex.put("label", "person");
        vertex.put("id", "name");
        vertex.put("field_mapping", Map.of("name", "name"));
        vertex.put("null_values", Collections.singletonList(""));
        struct.vertices = Collections.singletonList(vertex);
        struct.edges = Collections.emptyList();
        request.ingestionMapping.structs = Collections.singletonList(struct);
        return request;
    }

    private FileSetting captureFileSetting(List<String> lines, String format)
            throws Exception {
        Path uploadRoot = Files.createTempDirectory("hubble-ingest-capture");
        Path dataFile = uploadRoot.resolve("data." + format.toLowerCase());
        Files.write(dataFile, lines);

        TestIngestController controller = new TestIngestController();
        DatasourceService datasourceService =
                Mockito.mock(DatasourceService.class);
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        FileMappingService fileMappingService =
                Mockito.mock(FileMappingService.class);
        this.setField(controller, "config", this.mockConfig(uploadRoot));
        this.setField(controller, "datasourceService", datasourceService);
        this.setField(controller, "jobManagerService", jobService);
        this.setField(controller, "fileMappingService", fileMappingService);

        Datasource datasource = new Datasource();
        datasource.setId(1);
        Map<String, Object> datasourceConfig = new HashMap<>();
        datasourceConfig.put("type", "FILE");
        datasourceConfig.put("path", dataFile.toString());
        datasourceConfig.put("format", format);
        datasource.setDatasourceConfig(datasourceConfig);
        Mockito.when(datasourceService.get(1)).thenReturn(datasource);
        Mockito.when(fileMappingService.requirePathUnderUploadRoot(
                dataFile.toString())).thenReturn(dataFile.toFile());
        Mockito.when(jobService.createIngestTask(
                Mockito.any(JobManager.class), Mockito.any(FileMapping.class),
                Mockito.any(GraphConnection.class), Mockito.any(HugeClient.class)))
               .thenAnswer(invocation -> {
                   JobManager job = invocation.getArgument(0);
                   job.setId(7);
                   return LoadTask.builder().id(9).build();
               });
        this.bindRequestSession("alice");

        controller.createTask(this.request(dataFile));

        ArgumentCaptor<FileMapping> mappingCaptor =
                ArgumentCaptor.forClass(FileMapping.class);
        Mockito.verify(jobService).createIngestTask(
                Mockito.any(JobManager.class), mappingCaptor.capture(),
                Mockito.any(GraphConnection.class), Mockito.any(HugeClient.class));
        return mappingCaptor.getValue().getFileSetting();
    }

    private HugeConfig mockConfig(Path uploadRoot) {
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.UPLOAD_FILE_LOCATION))
               .thenReturn(uploadRoot.toString());
        Mockito.when(config.get(HubbleOptions.PD_ENABLED)).thenReturn(false);
        Mockito.when(config.get(HubbleOptions.PD_CLUSTER)).thenReturn("");
        Mockito.when(config.get(HubbleOptions.ROUTE_TYPE)).thenReturn("");
        Mockito.when(config.get(HubbleOptions.PD_PEERS)).thenReturn("");
        Mockito.when(config.get(HubbleOptions.SERVER_URL))
               .thenReturn("http://127.0.0.1:8080");
        return config;
    }

    private void bindRequestSession(String username) {
        MockHttpServletRequest request = new MockHttpServletRequest();
        request.getSession().setAttribute(Constant.TOKEN_KEY, "token");
        request.getSession().setAttribute(Constant.USERNAME_KEY, username);
        RequestContextHolder.setRequestAttributes(
                new ServletRequestAttributes(request));
    }

    private void setField(Object object, String name, Object value)
                          throws Exception {
        Class<?> type = object.getClass();
        while (type != null) {
            try {
                Field field = type.getDeclaredField(name);
                field.setAccessible(true);
                field.set(object, value);
                return;
            } catch (NoSuchFieldException ignored) {
                type = type.getSuperclass();
            }
        }
        throw new NoSuchFieldException(name);
    }

    private static class TestIngestController extends IngestController {

        private String checkedGraphSpace;
        private String writeGraphSpace;

        @Override
        protected HugeClient authClient(String graphSpace, String graph) {
            return Mockito.mock(HugeClient.class);
        }

        @Override
        protected void requireGraphSpaceAccess(HugeClient client,
                                               String graphSpace) {
            this.checkedGraphSpace = graphSpace;
        }

        @Override
        protected HugeClient requireGraphSpaceWrite(String graphSpace) {
            this.writeGraphSpace = graphSpace;
            return Mockito.mock(HugeClient.class);
        }
    }
}
