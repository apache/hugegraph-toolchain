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

package org.apache.hugegraph.service.load;

import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.nio.file.DirectoryStream;
import java.nio.file.FileAlreadyExistsException;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.nio.file.attribute.BasicFileAttributes;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.Date;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.locks.ReadWriteLock;
import java.util.function.LongConsumer;
import java.util.regex.Pattern;
import java.util.stream.Collectors;

import org.apache.commons.io.FileUtils;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.scheduling.annotation.Scheduled;
import org.springframework.stereotype.Service;
import org.springframework.transaction.annotation.Isolation;
import org.springframework.transaction.annotation.Transactional;
import org.springframework.web.multipart.MultipartFile;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.entity.enums.FileMappingStatus;
import org.apache.hugegraph.entity.load.FileMapping;
import org.apache.hugegraph.entity.load.FileSetting;
import org.apache.hugegraph.entity.load.FileUploadResult;
import org.apache.hugegraph.entity.load.JobManager;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.mapper.load.FileMappingMapper;
import org.apache.hugegraph.mapper.load.JobManagerMapper;
import org.apache.hugegraph.options.HubbleOptions;
import org.apache.hugegraph.util.HubbleUtil;
import org.apache.hugegraph.util.PageUtil;
import com.baomidou.mybatisplus.core.conditions.query.QueryWrapper;
import com.baomidou.mybatisplus.core.metadata.IPage;
import com.baomidou.mybatisplus.core.toolkit.Wrappers;
import com.baomidou.mybatisplus.extension.plugins.pagination.Page;

import lombok.extern.log4j.Log4j2;

@Log4j2
@Service
public class FileMappingService {

    public static final String CONN_PREIFX = "graph-connection-";
    public static final String JOB_PREIFX = "job-";
    public static final String FILE_PREIFX = "file-mapping-";
    // User upload names cannot contain consecutive dots.
    public static final String UPLOAD_ATTEMPT_PREFIX = ".upload..";
    private static final Pattern UPLOAD_ATTEMPT = Pattern.compile(
            Pattern.quote(UPLOAD_ATTEMPT_PREFIX) +
            "[1-9][0-9]*-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}");
    private static final Pattern UPLOAD_JOB = Pattern.compile(JOB_PREIFX + "[1-9][0-9]*");

    private static final String PART_CLEANUP_MARKER = "..upload-parts";
    private static final String TOKEN_SUFFIX_CHARS =
            "0123456789abcdefghijklmnopqrstuvwxyz";
    private static final int TOKEN_SUFFIX_LENGTH = 4;
    private static final SecureRandom TOKEN_RANDOM = new SecureRandom();

    @Autowired
    private HugeConfig config;
    @Autowired
    private FileMappingMapper mapper;
    @Autowired
    private JobManagerMapper jobManagerMapper;
    @Autowired
    private LoadTaskService taskService;

    private final Map<String, ReadWriteLock> uploadingTokenLocks;

    public FileMappingService() {
        this.uploadingTokenLocks = new ConcurrentHashMap<>();
    }

    public Map<String, ReadWriteLock> getUploadingTokenLocks() {
        return this.uploadingTokenLocks;
    }

    public FileMapping get(int id) {
        return this.mapper.selectById(id);
    }

    public FileMapping get(String graphSpace, String graph, int jobId, int id) {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.eq("id", id)
             .eq("graphspace", graphSpace)
             .eq("graph", graph)
             .eq("job_id", jobId);
        return this.mapper.selectOne(query);
    }

    public FileMapping get(String graphSpace, String graph, int jobId,
                           String fileName) {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.eq("graphspace", graphSpace)
             .eq("graph", graph)
             .eq("job_id", jobId)
             .eq("name", fileName);
        return this.mapper.selectOne(query);
    }

    public List<FileMapping> listAll() {
        return this.mapper.selectList(null);
    }

    public List<FileMapping> listByJob(int jobId) {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.eq("job_id", jobId);
        return this.mapper.selectList(query);
    }

    public List<FileMapping> listByJob(String graphSpace, String graph,
                                       int jobId) {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.eq("graphspace", graphSpace)
             .eq("graph", graph)
             .eq("job_id", jobId);
        return this.mapper.selectList(query);
    }

    public IPage<FileMapping> list(String graphSpace, String graph, int jobId,
                                   int pageNo, int pageSize) {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.eq("graphspace", graphSpace);
        query.eq("graph", graph);
        query.eq("job_id", jobId);
        query.eq("file_status", FileMappingStatus.COMPLETED.getValue());
        query.orderByDesc("create_time");
        Page<FileMapping> page = new Page<>(pageNo,
                                            PageUtil.boundedSize(pageSize));
        return this.mapper.selectPage(page, query);
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void save(FileMapping mapping) {
        if (this.mapper.insert(mapping) != 1) {
            throw new InternalException("entity.insert.failed", mapping);
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void saveFreshUpload(FileMapping mapping) {
        // Keep the temporary path private to this transaction until the owned directory exists.
        this.save(mapping);
        Path path = Path.of(mapping.getPath());
        mapping.setPath(path.resolveSibling(UPLOAD_ATTEMPT_PREFIX + mapping.getId() + "-" + UUID.randomUUID())
                            .toString());
        Path directory = this.generatedUploadDirectory(mapping);
        try {
            Files.createDirectory(directory);
        } catch (IOException failure) {
            throw new InternalException("Failed to reserve upload directory '%s'", failure, directory);
        }
        try {
            this.update(mapping);
        } catch (RuntimeException | Error failure) {
            try {
                // This request created the directory and can only remove it while it is empty.
                Files.deleteIfExists(directory);
            } catch (IOException cleanupFailure) {
                failure.addSuppressed(cleanupFailure);
            }
            throw failure;
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void update(FileMapping mapping) {
        if (this.mapper.updateById(mapping) != 1) {
            throw new InternalException("entity.update.failed", mapping);
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void remove(int id) {
        if (this.mapper.deleteById(id) != 1) {
            throw new InternalException("entity.delete.failed", id);
        }
    }

    @Transactional(isolation = Isolation.READ_COMMITTED)
    public void detachFromJob(int mappingId, int jobId) {
        if (this.mapper.detachFromJob(mappingId, jobId) != 1) {
            throw new InternalException("entity.update.failed", mappingId);
        }
    }

    public String generateFileToken(int jobId, String fileName) {
        // Tokens are opaque to clients and bound to this job and filename.
        return this.fileTokenPrefix(jobId, fileName) +
               HubbleUtil.nowTime().getEpochSecond() + "-" +
               randomTokenSuffix();
    }

    public boolean matchesFileToken(int jobId, String fileName, String token) {
        return token != null && token.startsWith(this.fileTokenPrefix(jobId, fileName));
    }

    private static String randomTokenSuffix() {
        StringBuilder suffix = new StringBuilder(TOKEN_SUFFIX_LENGTH);
        for (int i = 0; i < TOKEN_SUFFIX_LENGTH; i++) {
            int index = TOKEN_RANDOM.nextInt(TOKEN_SUFFIX_CHARS.length());
            suffix.append(TOKEN_SUFFIX_CHARS.charAt(index));
        }
        return suffix.toString();
    }

    public long projectedPartSize(Path directory, String fileName,
                                  int index, long chunkSize) {
        return this.uploadPartSizes(directory, fileName, index, chunkSize).projected();
    }

    public UploadPartSizes uploadPartSizes(Path directory, String fileName,
                                          int index, long chunkSize) {
        if (Files.notExists(directory) || Files.isRegularFile(directory)) {
            return new UploadPartSizes(0L, chunkSize);
        }
        try {
            long staged = 0L;
            long replaced = 0L;
            for (UploadPart part : this.readParts(directory, fileName)) {
                staged = Math.addExact(staged, part.size());
                if (part.index() == index) {
                    replaced = part.size();
                }
            }
            // A completed output can survive with its staging row after metadata rolls back.
            Path merged = directory.resolve(fileName).normalize();
            long current = staged;
            if (directory.equals(merged.getParent()) && Files.isRegularFile(merged, LinkOption.NOFOLLOW_LINKS)) {
                current = Math.max(current, Files.size(merged));
            }
            return new UploadPartSizes(current, Math.addExact(staged - replaced, chunkSize));
        } catch (IOException | ArithmeticException e) {
            throw new InternalException("load.upload.merge-file.failed", e);
        }
    }

    public record UploadPartSizes(long current, long projected) {
    }

    public FileUploadResult uploadFile(MultipartFile srcFile, String fileName,
                                       int index, String dirPath) {
        FileUploadResult result = new FileUploadResult();
        result.setName(fileName);
        result.setSize(srcFile.getSize());

        Path directory = Path.of(dirPath);
        Path destFile = directory.resolve(fileName + "-" + index);
        Path pendingPart = directory.resolve(".part.tmp");
        try {
            Files.deleteIfExists(pendingPart);
            this.checkUsableSpace(directory, srcFile.getSize());
            srcFile.transferTo(pendingPart.toFile().getAbsoluteFile());
            if (Files.size(pendingPart) != srcFile.getSize()) {
                throw new IOException("The uploaded part size changed during transfer");
            }
            Files.move(pendingPart, destFile, StandardCopyOption.ATOMIC_MOVE,
                       StandardCopyOption.REPLACE_EXISTING);
            result.setStatus(FileUploadResult.Status.SUCCESS);
        } catch (Exception e) {
            log.error("Failed to save upload file part {}-{}", fileName, index, e);
            result.setStatus(FileUploadResult.Status.FAILURE);
            result.setCause(e.getMessage());
        } finally {
            this.deleteTemporaryUpload(pendingPart);
        }
        return result;
    }

    // The caller holds the upload file lock. A null result means the upload is incomplete.
    public MergedUpload tryMergePartFiles(String dirPath, String fileName, int total,
                                          LongConsumer validateSize) {
        Path directory = Path.of(dirPath);
        Path merged = directory.resolve(fileName);
        try {
            List<UploadPart> parts = this.readParts(directory, fileName);
            if (parts.size() != total) {
                return null;
            }
            parts.sort(Comparator.comparingInt(UploadPart::index));
            long size = 0L;
            for (int i = 0; i < total; i++) {
                UploadPart part = parts.get(i);
                if (part.index() != i) {
                    throw new InternalException("load.upload.merge-file.failed");
                }
                size = Math.addExact(size, part.size());
            }
            validateSize.accept(size);

            // An interrupted attempt can only leave output inside this mapping's directory.
            Files.deleteIfExists(merged);
            boolean linked = total == 1 && tryLinkUploadPart(merged, parts.get(0).path());
            try {
                if (linked) {
                    if (Files.size(merged) != size) {
                        throw new IOException("An upload part changed during merge");
                    }
                } else {
                    this.checkUsableSpace(directory, size);
                }
                Path marker = directory.resolve(PART_CLEANUP_MARKER);
                if (Files.notExists(marker, LinkOption.NOFOLLOW_LINKS)) {
                    Files.createFile(marker);
                }
            } catch (IOException failure) {
                if (linked) {
                    this.deleteTemporaryUpload(merged);
                }
                throw failure;
            }
            if (linked) {
                return new MergedUpload(merged, size);
            }
            try (OutputStream output = Files.newOutputStream(merged, StandardOpenOption.CREATE_NEW,
                                                             StandardOpenOption.WRITE)) {
                for (UploadPart part : parts) {
                    long written = Files.copy(part.path(), output);
                    if (written != part.size()) {
                        throw new IOException("An upload part changed during merge");
                    }
                }
            } catch (FileAlreadyExistsException failure) {
                throw failure;
            } catch (IOException failure) {
                this.deleteTemporaryUpload(merged);
                throw failure;
            }
            return new MergedUpload(merged, size);
        } catch (IOException | ArithmeticException e) {
            log.error("Failed to merge upload parts in {}", directory, e);
            throw new InternalException("load.upload.merge-file.failed", e);
        }
    }

    private static boolean tryLinkUploadPart(Path merged, Path part) throws IOException {
        try {
            Files.createLink(merged, part);
            return true;
        } catch (FileAlreadyExistsException failure) {
            throw failure;
        } catch (UnsupportedOperationException | IOException failure) {
            // A checked copy remains available on filesystems without hard links.
            log.debug("Could not link upload part {} while merging", part, failure);
            return false;
        }
    }

    public void finishMergedUpload(MergedUpload upload, boolean completed) {
        if (completed) {
            this.cleanupCommittedParts(upload.path());
        } else {
            this.deleteTemporaryUpload(upload.path());
            this.deleteTemporaryUpload(upload.path().resolveSibling(PART_CLEANUP_MARKER));
        }
    }

    public record MergedUpload(Path path, long size) {
    }

    private void cleanupCommittedParts(Path output) {
        Path directory = output.getParent();
        Path marker = directory.resolve(PART_CLEANUP_MARKER);
        try {
            for (UploadPart part : this.readParts(directory, output.getFileName().toString())) {
                Files.deleteIfExists(part.path());
            }
            Files.deleteIfExists(marker);
        } catch (IOException e) {
            log.warn("Failed to cleanup committed upload parts in {}", directory, e);
        }
    }

    private List<UploadPart> readParts(Path directory, String fileName)
            throws IOException {
        String prefix = fileName + "-";
        List<UploadPart> parts = new ArrayList<>();
        try (DirectoryStream<Path> files = Files.newDirectoryStream(directory)) {
            for (Path file : files) {
                String name = file.getFileName().toString();
                if (!name.startsWith(prefix)) {
                    continue;
                }
                String suffix = name.substring(prefix.length());
                int index;
                try {
                    index = Integer.parseInt(suffix);
                } catch (NumberFormatException e) {
                    continue;
                }
                if (index < 0 || !suffix.equals(Integer.toString(index))) {
                    continue;
                }
                BasicFileAttributes attrs = Files.readAttributes(file, BasicFileAttributes.class,
                                                                  LinkOption.NOFOLLOW_LINKS);
                if (!attrs.isRegularFile()) {
                    throw new IOException("An upload part is not a regular file");
                }
                parts.add(new UploadPart(file, index, attrs.size()));
            }
        }
        return parts;
    }

    private void checkUsableSpace(Path directory, long needed) throws IOException {
        // Advisory only. Concurrent disk writers and servlet multipart spooling are outside this check.
        if (Files.getFileStore(directory).getUsableSpace() < needed) {
            throw new IOException("Not enough disk space to stage the upload");
        }
    }

    private void deleteTemporaryUpload(Path path) {
        if (path == null) {
            return;
        }
        try {
            if (Files.isDirectory(path, LinkOption.NOFOLLOW_LINKS)) {
                FileUtils.deleteDirectory(path.toFile());
            } else {
                Files.deleteIfExists(path);
            }
        } catch (IOException e) {
            log.warn("Failed to remove temporary upload {}", path, e);
        }
    }

    private record UploadPart(Path path, int index, long size) {
    }

    public void extractColumns(FileMapping mapping) {
        File file = this.requirePathUnderUploadRoot(mapping.getPath());
        FileSetting setting = mapping.getFileSetting();
        FilePreviewReader.Columns columns = FilePreviewReader.read(file.toPath(), setting);
        setting.setColumnNames(columns.names());
        setting.setColumnValues(columns.values());
    }

    public void deleteDiskFile(FileMapping mapping) {
        Path attempt = this.generatedUploadDirectory(mapping);
        if (attempt != null) {
            this.deletePathIfExists(attempt.toFile(), mapping.getId());
            return;
        }
        File file = this.requirePathUnderUploadRoot(mapping.getPath());
        File parent = file.getParentFile();
        if (file.isDirectory() || parent == null) {
            this.deletePathIfExists(file, mapping.getId());
            return;
        }

        Path configuredPath = Path.of(mapping.getPath()).toAbsolutePath().normalize();
        Path configuredParent = configuredPath.getParent();
        String directoryName = configuredParent.getFileName() == null ?
                               "" : configuredParent.getFileName().toString();
        File grandparent = parent.getParentFile();
        boolean multipartDirectory = grandparent != null && grandparent.getName().startsWith(JOB_PREIFX) &&
                                     ((FILE_PREIFX + mapping.getId()).equals(directoryName) ||
                                      directoryName.equals(mapping.getName()) &&
                                      configuredPath.getFileName().toString().equals(mapping.getName()));
        boolean directIngestDirectory = grandparent != null &&
                                        grandparent.toPath().equals(this.uploadRootPath().resolve("ingest"));
        this.deletePathIfExists(multipartDirectory || directIngestDirectory ? parent : file, mapping.getId());
    }

    public void cleanupMappings(List<FileMapping> mappings) {
        for (FileMapping mapping : mappings) {
            this.tryCleanupMapping(mapping);
        }
    }

    @Scheduled(fixedRate = 10 * 60 * 1000, scheduler = "maintenanceScheduler")
    public void deleteOrphanedJobFiles() {
        this.cleanupMappings(this.findOrphansAndRecoverParts());
    }

    @Scheduled(fixedRate = 10 * 60 * 1000, scheduler = "maintenanceScheduler")
    public void deleteUnfinishedFile() {
        QueryWrapper<FileMapping> query = Wrappers.query();
        query.in("file_status", FileMappingStatus.UPLOADING.getValue(),
                 FileMappingStatus.FAILURE.getValue());
        List<FileMapping> mappings = this.mapper.selectList(query);
        long threshold = this.config.get(
                         HubbleOptions.UPLOAD_FILE_MAX_TIME_CONSUMING) * 1000;
        Date now = HubbleUtil.nowDate();
        for (FileMapping mapping : mappings) {
            Date updateTime = mapping.getUpdateTime();
            long duration = now.getTime() - updateTime.getTime();
            if (duration > threshold) {
                this.tryDeleteUnfinishedMapping(mapping);
            }
        }
    }

    public File requirePathUnderUploadRoot(String filePath) {
        return this.requirePathUnderUploadRoot(new File(filePath));
    }

    private void deletePathIfExists(File path, int mappingId) {
        File safePath = this.requirePathUnderUploadRoot(path);
        if (safePath.toPath().equals(this.uploadRootPath())) {
            throw new InternalException("load.upload.file.path.outside-root", safePath, this.uploadRootPath());
        }
        if (!safePath.exists()) {
            log.info("Skip deleting path {} for mapping {} because it no " +
                     "longer exists", safePath, mappingId);
            return;
        }

        log.info("Prepare to delete directory {}", safePath);
        try {
            FileUtils.forceDelete(safePath);
        } catch (IOException e) {
            throw new InternalException("Failed to delete directory " +
                                        "corresponded to the file id %s, " +
                                        "please delete it manually",
                                        e, mappingId);
        }
    }

    private List<FileMapping> findOrphansAndRecoverParts() {
        List<FileMapping> mappings = this.mapper.selectList(null);
        if (mappings.isEmpty()) {
            return Collections.emptyList();
        }

        Set<Integer> jobIds = mappings.stream()
                                      .map(FileMapping::getJobId)
                                      .filter(jobId -> jobId != null)
                                      .collect(Collectors.toSet());
        if (jobIds.isEmpty()) {
            return new ArrayList<>(mappings);
        }

        List<JobManager> jobs = this.jobManagerMapper.selectBatchIds(jobIds);
        Set<Integer> existingJobIds = jobs.stream()
                                          .map(JobManager::getId)
                                          .collect(Collectors.toCollection(
                                                  HashSet::new));
        List<FileMapping> orphans = new ArrayList<>();
        for (FileMapping mapping : mappings) {
            if (mapping.getJobId() == null || !existingJobIds.contains(mapping.getJobId())) {
                orphans.add(mapping);
            } else {
                this.recoverCommittedParts(mapping);
            }
        }
        return orphans;
    }

    private boolean isMultipartUploadDirectory(Path root, Path directory, FileMapping mapping) {
        if (directory == null || !directory.startsWith(root) || root.relativize(directory).getNameCount() != 3 ||
            mapping.getName() == null) {
            return false;
        }
        Path connection = root.resolve(CONN_PREIFX + mapping.getGraphSpace() + "-" + mapping.getGraph());
        Path job = directory.getParent();
        String name = directory.getFileName().toString();
        if (!job.getParent().equals(connection)) {
            return false;
        }
        boolean sameJob = job.getFileName().toString().equals(JOB_PREIFX + mapping.getJobId());
        if (!name.startsWith(UPLOAD_ATTEMPT_PREFIX)) {
            return sameJob && name.equals(mapping.getName());
        }
        // Detach stores -id as jobId, preserving the mapping's identity for deferred cleanup.
        Integer id = mapping.getId();
        boolean detached = id != null && Integer.valueOf(-id).equals(mapping.getJobId());
        return id != null && name.startsWith(UPLOAD_ATTEMPT_PREFIX + id + "-") &&
               UPLOAD_ATTEMPT.matcher(name).matches() && UPLOAD_JOB.matcher(job.getFileName().toString()).matches() &&
               (sameJob || detached);
    }

    private Path generatedUploadDirectory(FileMapping mapping) {
        Path path = Path.of(mapping.getPath()).toAbsolutePath().normalize();
        Path root = this.storedUploadRoot(path);
        if (!path.startsWith(root)) {
            return null;
        }
        Path relative = root.relativize(path);
        if (relative.getNameCount() < 3 || !relative.getName(0).toString().startsWith(CONN_PREIFX) ||
            !relative.getName(1).toString().startsWith(JOB_PREIFX) ||
            !relative.getName(2).toString().startsWith(UPLOAD_ATTEMPT_PREFIX)) {
            return null;
        }

        Path directory = root.resolve(relative.subpath(0, 3));
        boolean completedFile = directory.equals(path.getParent()) &&
                                path.getFileName().toString().equals(mapping.getName());
        if (!this.isMultipartUploadDirectory(root, directory, mapping) ||
            (!path.equals(directory) && !completedFile)) {
            throw new InternalException("Invalid upload directory for mapping %s", mapping.getId());
        }

        Path resolved = this.uploadRootPath();
        for (Path component : root.relativize(directory)) {
            resolved = resolved.resolve(component);
            if (Files.isSymbolicLink(resolved)) {
                throw new InternalException("Invalid upload directory for mapping %s", mapping.getId());
            }
        }
        return resolved;
    }

    private void recoverCommittedParts(FileMapping mapping) {
        if (mapping.getFileStatus() != FileMappingStatus.COMPLETED || mapping.getPath() == null ||
            mapping.getName() == null) {
            return;
        }
        try {
            Path path = Path.of(mapping.getPath()).toAbsolutePath().normalize();
            Path root = this.storedUploadRoot(path);
            if (!path.getFileName().toString().equals(mapping.getName()) ||
                !this.isMultipartUploadDirectory(root, path.getParent(), mapping) ||
                !Files.isRegularFile(path.resolveSibling(PART_CLEANUP_MARKER), LinkOption.NOFOLLOW_LINKS)) {
                return;
            }

            try (var reservation = this.taskService.tryReserveJobForPartCleanup(mapping.getJobId())) {
                if (reservation == null) {
                    return;
                }
                FileMapping current = this.get(mapping.getId());
                if (current == null || current.getFileStatus() != FileMappingStatus.COMPLETED ||
                    !mapping.getJobId().equals(current.getJobId()) || !mapping.getPath().equals(current.getPath())) {
                    return;
                }
                // Do not follow a link from a formerly owned path into another directory.
                Path directory = this.uploadRootPath();
                for (Path component : root.relativize(path.getParent())) {
                    directory = directory.resolve(component);
                    if (!Files.isDirectory(directory, LinkOption.NOFOLLOW_LINKS)) {
                        return;
                    }
                }
                Path output = directory.resolve(path.getFileName());
                if (Files.isRegularFile(output, LinkOption.NOFOLLOW_LINKS) &&
                    Files.size(output) == current.getTotalSize()) {
                    this.cleanupCommittedParts(output);
                }
            }
        } catch (IOException | RuntimeException e) {
            log.warn("Failed to recover committed upload parts for mapping {}", mapping.getId(), e);
        }
    }

    private void tryCleanupMapping(FileMapping mapping) {
        try {
            Path legacy = this.legacyMultipartPath(mapping);
            if (legacy == null) {
                this.cleanupMapping(mapping);
                return;
            }
            // An old deterministic path can still belong to a live legacy upload.
            int jobId = Integer.parseInt(legacy.getParent().getFileName().toString().substring(JOB_PREIFX.length()));
            try (var reservation = this.taskService.tryReserveJobForPartCleanup(jobId)) {
                if (reservation != null && !this.liveLegacyUploadOwns(legacy, jobId, mapping.getId())) {
                    this.cleanupMapping(mapping);
                }
            }
        } catch (IOException | RuntimeException e) {
            log.warn("Failed to cleanup disk file for mapping {} at {}",
                     mapping.getId(), mapping.getPath(), e);
        }
    }

    private void cleanupMapping(FileMapping mapping) {
        if (mapping.getJobId() != null) {
            this.removeUploadingTokens(mapping.getJobId(), mapping.getName());
        }
        this.deleteDiskFile(mapping);
        this.removeCleanupRecord(mapping.getId());
    }

    private Path legacyMultipartPath(FileMapping mapping) {
        Path path = Path.of(mapping.getPath()).toAbsolutePath().normalize();
        Path root = this.storedUploadRoot(path);
        if (!path.startsWith(root)) {
            return null;
        }
        Path relative = root.relativize(path);
        int levels = relative.getNameCount();
        String connection = CONN_PREIFX + mapping.getGraphSpace() + "-" + mapping.getGraph();
        if ((levels != 3 && levels != 4) || !relative.getName(0).toString().equals(connection) ||
            !UPLOAD_JOB.matcher(relative.getName(1).toString()).matches() ||
            !relative.getName(2).toString().equals(mapping.getName()) ||
            !path.getFileName().toString().equals(mapping.getName())) {
            return null;
        }
        return root.resolve(relative.subpath(0, 3));
    }

    private boolean liveLegacyUploadOwns(Path legacy, int jobId, int mappingId) throws IOException {
        Path safeLegacy = this.requirePathUnderUploadRoot(legacy.toString()).toPath();
        for (FileMapping current : this.listByJob(jobId)) {
            if (current.getId() == mappingId || current.getPath() == null) {
                continue;
            }
            Path owned = this.requirePathUnderUploadRoot(current.getPath()).toPath();
            if (owned.startsWith(safeLegacy) ||
                Files.exists(safeLegacy) && Files.exists(owned) &&
                (Files.isSameFile(safeLegacy, owned) || Files.isSameFile(safeLegacy, owned.getParent()))) {
                return true;
            }
        }
        return false;
    }

    private void removeCleanupRecord(int mappingId) {
        int deleted = this.mapper.deleteById(mappingId);
        if (deleted == 1) {
            return;
        }
        if (deleted == 0) {
            log.info("Skip removing file mapping {} because it no longer " +
                     "exists", mappingId);
            return;
        }
        throw new InternalException("entity.delete.failed", mappingId);
    }

    private File requirePathUnderUploadRoot(File file) {
        Path uploadRootPath = this.uploadRootPath();
        Path targetPath = this.normalizePath(file);
        if (!targetPath.startsWith(uploadRootPath)) {
            throw new InternalException("load.upload.file.path.outside-root",
                                        targetPath, uploadRootPath);
        }
        return targetPath.toFile();
    }

    private Path storedUploadRoot(Path path) {
        // Multipart paths use the configured root. Ingest records paths resolved by the filesystem.
        Path configured = Path.of(this.config.get(HubbleOptions.UPLOAD_FILE_LOCATION)).toAbsolutePath().normalize();
        return path.startsWith(configured) ? configured : this.uploadRootPath();
    }

    private Path uploadRootPath() {
        return this.normalizePath(new File(this.config.get(HubbleOptions.UPLOAD_FILE_LOCATION)));
    }

    private Path normalizePath(File file) {
        Path path = file.toPath().toAbsolutePath().normalize();
        try {
            if (file.exists()) {
                return path.toRealPath();
            }
            Path existing = path.getParent();
            while (existing != null && !Files.exists(existing)) {
                existing = existing.getParent();
            }
            if (existing != null) {
                Path resolvedParent = existing.toRealPath();
                return resolvedParent.resolve(existing.relativize(path))
                                     .normalize();
            }
        } catch (IOException e) {
            throw new InternalException("Failed to resolve upload path '%s'",
                                        e, file);
        }
        return path;
    }

    private void tryDeleteUnfinishedMapping(FileMapping mapping) {
        if (mapping.getJobId() == null || mapping.getJobId() < 0) {
            this.tryCleanupMapping(mapping);
            return;
        }
        try (LoadTaskService.TaskReservation reservation = this.taskService.reserveJob(mapping.getJobId())) {
            FileMapping current = this.get(mapping.getId());
            if (current == null || (current.getFileStatus() != FileMappingStatus.UPLOADING &&
                                    current.getFileStatus() != FileMappingStatus.FAILURE)) {
                return;
            }
            long threshold = this.config.get(HubbleOptions.UPLOAD_FILE_MAX_TIME_CONSUMING) * 1000;
            if (HubbleUtil.nowDate().getTime() - current.getUpdateTime().getTime() <= threshold) {
                return;
            }
            this.removeUploadingTokens(mapping.getJobId(), mapping.getName());
            this.deleteUnfinishedMapping(current);
        }
    }

    private void deleteUnfinishedMapping(FileMapping mapping) {
        String filePath = mapping.getPath();
        try {
            Path attempt = this.generatedUploadDirectory(mapping);
            if (attempt != null) {
                this.deletePathIfExists(attempt.toFile(), mapping.getId());
            } else {
                File file = this.requirePathUnderUploadRoot(filePath);
                if (file.exists()) {
                    FileUtils.forceDelete(file);
                }
            }
        } catch (IOException e) {
            log.warn("Failed to delete expired uploading file {}",
                     filePath, e);
            return;
        } catch (RuntimeException e) {
            log.warn("Skip deleting expired uploading file {} because the " +
                     "path is invalid", filePath, e);
            return;
        }
        this.remove(mapping.getId());
    }

    public void removeUploadingTokens(int jobId, String fileName) {
        String prefix = this.fileTokenPrefix(jobId, fileName);
        this.uploadingTokenLocks.keySet().removeIf(token -> token.startsWith(prefix));
    }

    public void removeJobUploadingTokens(int jobId) {
        String prefix = jobId + "-";
        this.uploadingTokenLocks.keySet().removeIf(token -> token.startsWith(prefix));
    }

    private String fileTokenPrefix(int jobId, String fileName) {
        return jobId + "-" + HubbleUtil.md5(fileName) + "-";
    }
}
