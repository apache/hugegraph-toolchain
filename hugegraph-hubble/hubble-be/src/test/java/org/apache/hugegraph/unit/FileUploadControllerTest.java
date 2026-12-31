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

package org.apache.hugegraph.unit;

import java.io.File;
import java.io.IOException;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Set;

import org.apache.commons.io.FileUtils;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mockito.ArgumentCaptor;
import org.mockito.MockedStatic;
import org.mockito.Mockito;
import org.springframework.mock.web.MockMultipartFile;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.controller.load.FileUploadController;
import org.apache.hugegraph.entity.enums.FileMappingStatus;
import org.apache.hugegraph.entity.enums.JobStatus;
import org.apache.hugegraph.entity.load.FileMapping;
import org.apache.hugegraph.entity.load.FileUploadResult;
import org.apache.hugegraph.entity.load.JobManager;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.service.load.FileMappingService;
import org.apache.hugegraph.service.load.JobManagerService;
import org.apache.hugegraph.testutil.Assert;

public class FileUploadControllerTest {

    @Rule
    public TemporaryFolder folder = new TemporaryFolder();

    @Test
    public void testCheckFileValidAcceptsUppercaseTrimmedFormat()
           throws Exception {
        FileUploadController controller = this.controller(" CSV ", " TXT ");
        MockMultipartFile file = new MockMultipartFile("file", "HLM.TXT",
                                                       "text/plain",
                                                       "name\nmarko".getBytes());
        JobManager job = JobManager.builder()
                                   .id(1)
                                   .jobStatus(JobStatus.UPLOADING)
                                   .build();

        this.checkFileValid(controller, job, file, "HLM.TXT");
    }

    @Test
    public void testCheckFileValidSkipsNullAndBlankWhitelistItems()
           throws Exception {
        FileUploadController controller = this.controller(" CSV ", null, " ",
                                                          " TXT ");
        MockMultipartFile file = new MockMultipartFile("file", "HLM.TXT",
                                                       "text/plain",
                                                       "name\nmarko".getBytes());
        JobManager job = JobManager.builder()
                                   .id(1)
                                   .jobStatus(JobStatus.UPLOADING)
                                   .build();

        this.checkFileValid(controller, job, file, "HLM.TXT");
    }

    @Test
    public void testCheckFileValidRejectsMissingExtension() throws Exception {
        FileUploadController controller = this.controller("csv", "txt");
        MockMultipartFile file = new MockMultipartFile("file", "HLM",
                                                       "text/plain",
                                                       "name\nmarko".getBytes());
        JobManager job = JobManager.builder()
                                   .id(1)
                                   .jobStatus(JobStatus.UPLOADING)
                                   .build();

        Assert.assertThrows(ExternalException.class, () -> {
            this.checkFileValid(controller, job, file, "HLM");
        });
    }

    @Test
    public void testCheckFileValidRejectsEmptyWhitelist() throws Exception {
        FileUploadController controller = this.controller((String[]) null);
        MockMultipartFile file = new MockMultipartFile("file", "HLM.TXT",
                                                       "text/plain",
                                                       "name\nmarko".getBytes());
        JobManager job = JobManager.builder()
                                   .id(1)
                                   .jobStatus(JobStatus.UPLOADING)
                                   .build();

        Assert.assertThrows(ExternalException.class, () -> {
            this.checkFileValid(controller, job, file, "HLM.TXT");
        });
    }

    @Test
    public void testReserveUploadQuotaUsesGraphRouteForNewMapping()
           throws Exception {
        FileUploadController controller = this.controller("csv");
        FileMappingService service = Mockito.mock(FileMappingService.class);
        Path uploadRoot = this.folder.newFolder("quota-upload").toPath();
        Path uploadPath = uploadRoot.resolve("data.csv");
        FileMappingService pathValidator = this.fileMappingService(uploadRoot);
        Mockito.when(service.requirePathUnderUploadRoot(Mockito.anyString()))
               .thenAnswer(call -> pathValidator.requirePathUnderUploadRoot(call.getArgument(0)));
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        JobManager job = JobManager.builder().id(1).jobSize(20L).build();
        Mockito.when(jobService.get("DEFAULT", "hugegraph", 1))
               .thenReturn(job);
        Mockito.when(service.get("DEFAULT", "hugegraph", 1, "data.csv"))
               .thenReturn(null);
        Mockito.when(service.listByJob(1)).thenReturn(Collections.emptyList());
        this.setField(controller, "service", service);
        this.setField(controller, "jobService", jobService);

        FileMapping mapping = this.reserveUploadQuota(controller, "DEFAULT",
                                                      "hugegraph", 1,
                                                      "data.csv",
                                                      uploadPath.toString(), 10L);

        ArgumentCaptor<FileMapping> captor = ArgumentCaptor.forClass(
                                             FileMapping.class);
        Mockito.verify(service).saveFreshUpload(captor.capture());
        Assert.assertEquals(mapping, captor.getValue());
        Assert.assertEquals("DEFAULT", mapping.getGraphSpace());
        Assert.assertEquals("hugegraph", mapping.getGraph());
        Assert.assertEquals("data.csv", mapping.getName());
        Assert.assertEquals(uploadPath.toString(), mapping.getPath());
        Assert.assertFalse(Files.exists(uploadPath));
        Assert.assertEquals(0L, mapping.getTotalSize());
        Assert.assertEquals(FileMappingStatus.UPLOADING,
                            mapping.getFileStatus());

        Path failedPath = uploadRoot.resolve("failed.csv");
        Mockito.doThrow(new InternalException("database failure")).when(service).saveFreshUpload(Mockito.any());
        Assert.assertThrows(InternalException.class, () ->
                this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                        "failed.csv", failedPath.toString(), 10L));
        Assert.assertFalse(Files.exists(failedPath));
        Assert.assertFalse(Files.exists(uploadPath));
    }

    @Test
    public void testReserveUploadQuotaRejectsCompletedDuplicate()
           throws Exception {
        FileUploadController controller = this.controller("csv");
        FileMappingService service = Mockito.mock(FileMappingService.class);
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        JobManager job = JobManager.builder().id(1).jobSize(20L).build();
        FileMapping completed = new FileMapping("DEFAULT", "hugegraph",
                                                "data.csv",
                                                "upload/old.csv");
        completed.setFileStatus(FileMappingStatus.COMPLETED);
        Mockito.when(jobService.get("DEFAULT", "hugegraph", 1))
               .thenReturn(job);
        Mockito.when(service.get("DEFAULT", "hugegraph", 1, "data.csv"))
               .thenReturn(completed);
        this.setField(controller, "service", service);
        this.setField(controller, "jobService", jobService);

        Assert.assertThrows(ExternalException.class, () -> {
            this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                    "data.csv", "upload/data.csv", 10L);
        });
        Mockito.verify(service, Mockito.never()).saveFreshUpload(Mockito.any());
        Mockito.verify(service, Mockito.never()).update(Mockito.any());
    }

    @Test
    public void testReserveUploadQuotaRetainsCommittedSizeForExistingMapping()
           throws Exception {
        FileUploadController controller = this.controller("csv");
        FileMappingService service = Mockito.mock(FileMappingService.class);
        Path uploadRoot = this.folder.newFolder("quota-upload").toPath();
        Path uploadPath = uploadRoot.resolve("data.csv");
        FileMappingService pathValidator = this.fileMappingService(uploadRoot);
        Mockito.when(service.requirePathUnderUploadRoot(Mockito.anyString()))
               .thenAnswer(call -> pathValidator.requirePathUnderUploadRoot(call.getArgument(0)));
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        JobManager job = JobManager.builder().id(1).jobSize(20L).build();
        Path registeredPath = uploadRoot.resolve("registered-upload");
        Mockito.when(service.uploadPartSizes(Mockito.any(Path.class), Mockito.eq("data.csv"),
                                            Mockito.eq(-1), Mockito.eq(0L)))
               .thenReturn(new FileMappingService.UploadPartSizes(0L, 0L));
        FileMapping existing = new FileMapping("DEFAULT", "hugegraph",
                                               "data.csv",
                                               registeredPath.toString());
        existing.setId(2);
        existing.setJobId(1);
        existing.setTotalSize(5L);
        existing.setFileStatus(FileMappingStatus.UPLOADING);
        List<FileMapping> uploading = new ArrayList<>();
        uploading.add(existing);
        Mockito.when(jobService.get("DEFAULT", "hugegraph", 1))
               .thenReturn(job);
        Mockito.when(service.get("DEFAULT", "hugegraph", 1, "data.csv"))
               .thenReturn(existing);
        Mockito.when(service.listByJob(1)).thenReturn(uploading);
        this.setField(controller, "service", service);
        this.setField(controller, "jobService", jobService);

        FileMapping mapping = this.reserveUploadQuota(controller, "DEFAULT",
                                                      "hugegraph", 1,
                                                      "data.csv",
                                                      uploadPath.toString(), 10L);

        Assert.assertEquals(existing, mapping);
        Assert.assertEquals(registeredPath.toString(), mapping.getPath());
        Assert.assertTrue(Files.isDirectory(registeredPath));
        Assert.assertFalse(Files.exists(uploadPath));
        Assert.assertEquals(5L, mapping.getTotalSize());
        Assert.assertEquals(FileMappingStatus.UPLOADING,
                            mapping.getFileStatus());
        Mockito.verify(service, Mockito.never()).update(existing);
        Mockito.verify(service, Mockito.never()).saveFreshUpload(Mockito.any());
    }

    @Test
    public void testChunkReservationsReuseDirectoryAndStillEnforceQuota()
           throws Exception {
        FileUploadController controller = this.controller("csv");
        Path uploadRoot = this.folder.newFolder("chunk-upload").toPath();
        Path uploadPath = uploadRoot.resolve("data.csv");
        Path registeredPath = uploadRoot.resolve("attempt");
        FileMappingService service = Mockito.spy(this.fileMappingService(uploadRoot));
        JobManagerService jobService = Mockito.mock(JobManagerService.class);
        JobManager job = JobManager.builder().id(1).jobSize(20L).build();
        Mockito.when(jobService.get("DEFAULT", "hugegraph", 1)).thenReturn(job);
        List<FileMapping> mappings = new ArrayList<>();
        Path otherPath = Files.createDirectory(uploadRoot.resolve("other.csv"));
        FileMapping other = new FileMapping("DEFAULT", "hugegraph", "other.csv", otherPath.toString());
        other.setId(3);
        other.setFileStatus(FileMappingStatus.UPLOADING);
        other.setTotalSize(5L);
        mappings.add(other);
        Mockito.doReturn(mappings).when(service).listByJob(1);
        Mockito.doAnswer(call -> mappings.size() == 1 ? null : mappings.get(1))
               .when(service).get("DEFAULT", "hugegraph", 1, "data.csv");
        Mockito.doAnswer(call -> {
            FileMapping mapping = call.getArgument(0);
            mapping.setId(2);
            mapping.setPath(registeredPath.toString());
            Files.createDirectory(registeredPath);
            mappings.add(mapping);
            return null;
        }).when(service).saveFreshUpload(Mockito.any());
        Mockito.doNothing().when(service).update(Mockito.any());
        this.setField(controller, "service", service);
        this.setField(controller, "jobService", jobService);

        for (int i = 0; i < 3; i++) {
            this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                    "data.csv", uploadPath.toString(), 10L);
            MockMultipartFile chunk = new MockMultipartFile(
                    "file", "data.csv", "text/csv", ("part" + i).getBytes());
            service.uploadFile(chunk, "data.csv", i, registeredPath.toString());
        }
        Mockito.verify(service, Mockito.times(3)).listByJob(1);
        Assert.assertFalse(Files.exists(uploadPath));
        Path outsidePath = uploadRoot.getParent().resolve("outside.csv");
        FileMapping registered = mappings.get(1);
        registered.setPath(outsidePath.toString());
        try {
            Assert.assertThrows(InternalException.class, () ->
                    this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                            "data.csv", uploadPath.toString(), 10L));
        } finally {
            registered.setPath(registeredPath.toString());
        }
        Assert.assertEquals(15L, service.tryMergePartFiles(registeredPath.toString(), "data.csv", 3,
                                                         size -> Assert.assertEquals(15L, size)).size());
        Assert.assertEquals("part0part1part2", Files.readString(registeredPath.resolve("data.csv")));

        // Increasing the declared size and a concurrently increased job size are still checked.
        Assert.assertThrows(ExternalException.class, () ->
                this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                        "data.csv", uploadPath.toString(), 1025L));
        job.setJobSize(2040L);
        Assert.assertThrows(ExternalException.class, () ->
                this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                        "data.csv", uploadPath.toString(), 10L));
        Assert.assertEquals(0L, mappings.get(1).getTotalSize());
    }

    @Test
    public void testFirstReservationRejectsNativeAliases() throws Exception {
        Path uploadRoot = this.folder.newFolder("alias-upload").toPath();
        for (String[] names : new String[][]{{"data.csv", "DATA.csv"},
                                             {"caf\u00e9.csv", "cafe\u0301.csv"}}) {
            Path original = Files.createDirectory(uploadRoot.resolve(names[0]));
            Path alias = uploadRoot.resolve(names[1]);
            // Exercise case/Unicode aliases where the native filesystem actually aliases them.
            if (!Files.exists(alias)) {
                Files.createSymbolicLink(alias, original);
            }
            Assert.assertTrue(Files.isSameFile(original, alias));
            FileUploadController controller = this.controller("csv");
            FileMappingService service = Mockito.spy(this.fileMappingService(uploadRoot));
            FileMapping existing = new FileMapping("DEFAULT", "hugegraph", names[0], original.toString());
            existing.setFileStatus(FileMappingStatus.UPLOADING);
            Mockito.doReturn(null).when(service).get("DEFAULT", "hugegraph", 1, names[1]);
            Mockito.doReturn(Collections.singletonList(existing)).when(service).listByJob(1);
            JobManagerService jobService = Mockito.mock(JobManagerService.class);
            Mockito.when(jobService.get("DEFAULT", "hugegraph", 1))
                   .thenReturn(JobManager.builder().id(1).jobSize(0L).build());
            this.setField(controller, "service", service);
            this.setField(controller, "jobService", jobService);

            Assert.assertThrows(ExternalException.class, () ->
                    this.reserveUploadQuota(controller, "DEFAULT", "hugegraph", 1,
                                            names[1], alias.toString(), 10L));
            Mockito.verify(service, Mockito.never()).saveFreshUpload(Mockito.any());
            Assert.assertTrue(Files.isDirectory(original));
        }
    }

    @Test
    public void testCheckTotalAndIndexValidRejectsIndexAtTotal()
           throws Exception {
        FileUploadController controller = this.controller("csv");

        Assert.assertThrows(InternalException.class, () -> {
            this.checkTotalAndIndexValid(controller, 2, 2);
        });
    }

    @Test
    public void testUploadFileUsesValidatedFileNameForPartPath()
           throws Exception {
        Path tempDir = Files.createTempDirectory("hubble-upload");
        try {
            FileMappingService service = new FileMappingService();
            MockMultipartFile file = new MockMultipartFile(
                    "file", "../evil.csv", "text/csv", "id,name".getBytes());

            service.uploadFile(file, "safe.csv", 0, tempDir.toString());

            Assert.assertTrue(Files.exists(tempDir.resolve("safe.csv-0")));
            Assert.assertFalse(Files.exists(tempDir.resolve("evil.csv-0")));
            Assert.assertFalse(Files.exists(tempDir.getParent()
                                                  .resolve("evil.csv-0")));
        } finally {
            FileUtils.deleteDirectory(tempDir.toFile());
        }
    }

    @Test
    public void testFailedReplacementKeepsPreviousPartAndRemovesPartialWrite() throws Exception {
        Path directory = this.folder.newFolder("failed-replacement").toPath();
        Path oldPart = Files.writeString(directory.resolve("data.csv-0"), "old");
        MockMultipartFile interrupted = new MockMultipartFile("file", "data.csv", "text/csv",
                                                               "new".getBytes()) {
            @Override
            public void transferTo(File destination) throws IOException {
                Files.writeString(destination.toPath(), "n");
                throw new IOException("Interrupted upload");
            }
        };
        FileMappingService service = new FileMappingService();
        FileUploadResult result = service.uploadFile(interrupted, "data.csv", 0, directory.toString());

        Assert.assertEquals(FileUploadResult.Status.FAILURE, result.getStatus());
        Assert.assertEquals("old", Files.readString(oldPart));
        try (var children = Files.list(directory)) {
            Assert.assertEquals(List.of(oldPart), children.toList());
        }
        MockMultipartFile retry = new MockMultipartFile("file", "data.csv", "text/csv", "new".getBytes());
        Assert.assertEquals(FileUploadResult.Status.SUCCESS,
                            service.uploadFile(retry, "data.csv", 0, directory.toString()).getStatus());
        Assert.assertEquals("new", Files.readString(oldPart));
    }

    @Test
    public void testMergeValidatesActualPartsBeforePublishingAndCanRetry() throws Exception {
        Path parent = this.folder.newFolder("merge-quota").toPath();
        Path directory = Files.createDirectory(parent.resolve("data.csv"));
        Path first = Files.writeString(directory.resolve("data.csv-0"), "first");
        Path second = Files.writeString(directory.resolve("data.csv-1"), "second");
        FileMappingService service = new FileMappingService();

        Assert.assertThrows(ExternalException.class, () ->
                service.tryMergePartFiles(directory.toString(), "data.csv", 2, size -> {
                    Assert.assertEquals(11L, size);
                    Assert.assertTrue(Files.isRegularFile(first));
                    Assert.assertTrue(Files.isRegularFile(second));
                    Assert.assertEquals(Set.of("data.csv-0", "data.csv-1"), Set.of(directory.toFile().list()));
                    throw new ExternalException("load.upload.file.exceed-single-size");
                }));
        try (var children = Files.list(parent)) {
            Assert.assertEquals(List.of(directory), children.toList());
        }

        Path stale = Files.writeString(parent.resolve("data.csv.all"), "stale legacy output");
        var merged = service.tryMergePartFiles(directory.toString(), "data.csv", 2,
                                               size -> Assert.assertEquals(11L, size));
        Assert.assertEquals("firstsecond", Files.readString(merged.path()));
        Assert.assertEquals("stale legacy output", Files.readString(stale));
        Assert.assertEquals("first", Files.readString(first));
        Assert.assertEquals("second", Files.readString(second));
        service.finishMergedUpload(merged, true);
        try (var children = Files.list(directory)) {
            Assert.assertEquals(List.of(merged.path()), children.toList());
        }
    }

    @Test
    public void testSinglePartLinksExistingBytesThroughRollbackAndCommit() throws Exception {
        Path directory = this.folder.newFolder("single-part").toPath();
        Path part = Files.writeString(directory.resolve("data.csv-0"), "contents");
        Path output = directory.resolve("data.csv");
        Path marker = directory.resolve("..upload-parts");
        FileMappingService service = new FileMappingService();

        var first = service.tryMergePartFiles(directory.toString(), "data.csv", 1, size -> {
            Assert.assertEquals(8L, size);
            Assert.assertFalse(Files.exists(output));
            Assert.assertFalse(Files.exists(marker));
        });
        Assert.assertTrue(Files.isSameFile(first.path(), part));
        Assert.assertTrue(Files.isRegularFile(marker));

        service.finishMergedUpload(first, false);

        Assert.assertEquals("contents", Files.readString(part));
        Assert.assertFalse(Files.exists(output));
        Assert.assertFalse(Files.exists(marker));

        var retry = service.tryMergePartFiles(directory.toString(), "data.csv", 1,
                                             size -> Assert.assertEquals(8L, size));
        service.finishMergedUpload(retry, true);

        Assert.assertEquals("contents", Files.readString(output));
        Assert.assertFalse(Files.exists(part));
        Assert.assertFalse(Files.exists(marker));
    }

    @Test
    public void testSinglePartCopiesWhenHardLinksAreUnsupported() throws Exception {
        Path directory = this.folder.newFolder("single-part-copy").toPath();
        Path part = Files.writeString(directory.resolve("data.csv-0"), "contents");
        Path output = directory.resolve("data.csv");
        FileMappingService service = new FileMappingService();
        try (MockedStatic<Files> files = Mockito.mockStatic(Files.class, call -> {
            if (call.getMethod().getName().equals("createLink")) {
                throw new UnsupportedOperationException();
            }
            return call.callRealMethod();
        })) {
            var merged = service.tryMergePartFiles(directory.toString(), "data.csv", 1,
                                                  size -> Assert.assertEquals(8L, size));
            files.verify(() -> Files.createLink(output, part));
            Assert.assertFalse(Files.isSameFile(part, output));
            Assert.assertEquals("contents", Files.readString(part));
            service.finishMergedUpload(merged, true);
        }
        Assert.assertEquals("contents", Files.readString(output));
        Assert.assertFalse(Files.exists(part));
    }

    @Test
    public void testLegacyUnfinishedCleanupLeavesSiblingFiles() throws Exception {
        Path root = this.folder.newFolder("legacy-unfinished").toPath();
        Path job = Files.createDirectory(root.resolve("job-1"));
        Path failed = Files.writeString(job.resolve("data.csv"), "uncommitted");
        Path sibling = Files.writeString(job.resolve("other.csv"), "completed");
        FileMapping mapping = new FileMapping("DEFAULT", "hugegraph", "data.csv", failed.toString());
        mapping.setId(2);
        mapping.setFileStatus(FileMappingStatus.UPLOADING);
        this.fileMappingService(root).deleteDiskFile(mapping);

        Assert.assertFalse(Files.exists(failed));
        Assert.assertEquals("completed", Files.readString(sibling));
    }

    private FileUploadController controller(String... formats) throws Exception {
        FileUploadController controller = new FileUploadController();
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.UPLOAD_FILE_FORMAT_LIST))
               .thenReturn(formats == null ? null : Arrays.asList(formats));
        Mockito.when(config.get(HubbleOptions.UPLOAD_SINGLE_FILE_SIZE_LIMIT))
               .thenReturn(1024L);
        Mockito.when(config.get(HubbleOptions.UPLOAD_TOTAL_FILE_SIZE_LIMIT))
               .thenReturn(2048L);
        this.setField(controller, "config", config);
        return controller;
    }

    private FileMappingService fileMappingService(Path uploadRoot)
            throws Exception {
        FileMappingService service = new FileMappingService();
        HugeConfig config = Mockito.mock(HugeConfig.class);
        Mockito.when(config.get(HubbleOptions.UPLOAD_FILE_LOCATION))
               .thenReturn(uploadRoot.toString());
        this.setField(service, "config", config);
        return service;
    }

    private void checkFileValid(FileUploadController controller, JobManager job,
                                MockMultipartFile file, String fileName)
                                throws Exception {
        Method method = FileUploadController.class.getDeclaredMethod("checkFileValid",
                                                                    String.class,
                                                                    String.class,
                                                                    int.class,
                                                                    JobManager.class,
                                                            org.springframework.web.multipart.MultipartFile.class,
                                                                    String.class);
        method.setAccessible(true);
        try {
            method.invoke(controller, "DEFAULT", "hugegraph", 1, job, file,
                          fileName);
        } catch (InvocationTargetException e) {
            Throwable cause = e.getCause();
            if (cause instanceof Exception) {
                throw (Exception) cause;
            }
            throw e;
        }
    }

    private FileMapping reserveUploadQuota(FileUploadController controller,
                                           String graphSpace, String graph,
                                           int jobId, String fileName,
                                           String filePath,
                                           Long sourceFileSize)
                                           throws Exception {
        Method method = FileUploadController.class.getDeclaredMethod(
                        "reserveUploadQuota", String.class, String.class,
                        int.class, String.class, String.class, Long.class,
                        int.class, int.class, long.class);
        method.setAccessible(true);
        try {
            Object reservation = method.invoke(controller, graphSpace, graph, jobId, fileName,
                                               filePath, sourceFileSize, 2, -1, 0L);
            Method mapping = reservation.getClass().getDeclaredMethod("mapping");
            mapping.setAccessible(true);
            return (FileMapping) mapping.invoke(reservation);
        } catch (InvocationTargetException e) {
            Throwable cause = e.getCause();
            if (cause instanceof Exception) {
                throw (Exception) cause;
            }
            throw e;
        }
    }

    private void checkTotalAndIndexValid(FileUploadController controller,
                                         int total, int index)
                                         throws Exception {
        Method method = FileUploadController.class.getDeclaredMethod(
                        "checkTotalAndIndexValid", int.class, int.class);
        method.setAccessible(true);
        try {
            method.invoke(controller, total, index);
        } catch (InvocationTargetException e) {
            Throwable cause = e.getCause();
            if (cause instanceof Exception) {
                throw (Exception) cause;
            }
            throw e;
        }
    }

    private void setField(Object object, String name, Object value) throws Exception {
        Field field = object.getClass().getDeclaredField(name);
        field.setAccessible(true);
        field.set(object, value);
    }
}
