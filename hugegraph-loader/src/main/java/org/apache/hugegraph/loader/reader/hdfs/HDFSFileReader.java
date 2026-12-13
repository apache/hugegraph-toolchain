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

package org.apache.hugegraph.loader.reader.hdfs;

import java.io.IOException;
import java.io.InputStream;
import java.nio.file.Paths;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.List;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

import org.apache.commons.lang3.StringUtils;
import org.apache.hadoop.conf.Configuration;
import org.apache.hadoop.fs.FileChecksum;
import org.apache.hadoop.fs.FileStatus;
import org.apache.hadoop.fs.FileUtil;
import org.apache.hadoop.fs.FileSystem;
import org.apache.hadoop.fs.Path;
import org.apache.hadoop.security.UserGroupInformation;

import org.apache.hugegraph.loader.constant.Constants;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.progress.FileItemProgress;
import org.apache.hugegraph.loader.progress.InputItemProgress;
import org.apache.hugegraph.loader.source.file.Compression;
import org.apache.hugegraph.loader.source.InputSource;
import org.apache.hugegraph.loader.source.SourceEndpoint;
import org.apache.hugegraph.loader.source.file.DirFilter;
import org.apache.hugegraph.loader.source.file.FileFilter;
import org.apache.hugegraph.loader.source.hdfs.HDFSSource;
import org.apache.hugegraph.loader.source.hdfs.KerberosConfig;
import org.slf4j.Logger;

import org.apache.hugegraph.loader.reader.Readable;
import org.apache.hugegraph.loader.reader.file.FileLineFetcher;
import org.apache.hugegraph.loader.reader.file.FileReader;
import org.apache.hugegraph.loader.reader.file.OrcFileLineFetcher;
import org.apache.hugegraph.loader.reader.file.ParquetFileLineFetcher;
import org.apache.hugegraph.util.Log;
import com.google.common.collect.ImmutableSet;

public class HDFSFileReader extends FileReader {

    private static final Logger LOG = Log.logger(HDFSFileReader.class);

    private final FileSystem hdfs;
    private final Configuration conf;

    /**
     * Only supports single cluster
     */
    private static boolean hasLogin = false;

    public static final ScheduledExecutorService RELOGIN_EXECUTOR =
            Executors.newSingleThreadScheduledExecutor();
    private static boolean isCheckKerberos = false;

    public HDFSFileReader(HDFSSource source) {
        super(source);
        try {
            this.conf = this.loadConfiguration();
            this.enableKerberos(source);
            this.hdfs = getFileSystem(this.conf);
        } catch (IOException | RuntimeException e) {
            throw new LoadException("Failed to initialize file system for %s (%s)", source.description(),
                                    e.getClass().getSimpleName());
        }
    }

    public FileSystem getFileSystem(Configuration conf) throws IOException {
        return FileSystem.get(conf);
    }

    private void enableKerberos(HDFSSource source) throws IOException {
        KerberosConfig kerberosConfig = source.kerberosConfig();
        if (kerberosConfig != null && kerberosConfig.enable()) {
            System.setProperty("java.security.krb5.conf",
                               kerberosConfig.krb5Conf());
            UserGroupInformation.setConfiguration(this.conf);
            synchronized (HDFSFileReader.class) {
                if (!hasLogin) {
                    UserGroupInformation.loginUserFromKeytab(
                            kerberosConfig.principal(),
                            kerberosConfig.keyTab());
                    hasLogin = true;
                }
            }

            cronCheckKerberos();
        }
    }

    private static void cronCheckKerberos() {
        if (!isCheckKerberos) {
            RELOGIN_EXECUTOR.scheduleAtFixedRate(
                    new Runnable() {
                        @Override
                        public void run() {
                            try {
                                UserGroupInformation
                                        .getCurrentUser()
                                        .checkTGTAndReloginFromKeytab();
                                LOG.info("Check Kerberos Tgt And " +
                                         "Relogin From Keytab Finish.");
                            } catch (IOException e) {
                                LOG.error("Failed to renew HDFS Kerberos login ({})", e.getClass().getSimpleName());
                            }
                        }
                    }, 0, 10, TimeUnit.MINUTES);
            LOG.info("Start Check Keytab TGT And Relogin Job Success.");

            isCheckKerberos = true;
        }
    }

    public FileSystem fileSystem() {
        return this.hdfs;
    }

    @Override
    public HDFSSource source() {
        return (HDFSSource) super.source();
    }

    @Override
    public FileReader newFileReader(InputSource source, Readable readable) {
        HDFSFileReader reader = new HDFSFileReader((HDFSSource) source);
        reader.readables(ImmutableSet.of(readable).iterator());
        return reader;
    }

    public void close() {
        super.close();
        //closeFileSystem(this.hdfs);
    }

    public void closeFileSystem(FileSystem fileSystem) {
        try {
            fileSystem.close();
        } catch (IOException e) {
            LOG.warn("Failed to close file system for {} ({})", this.source().description(),
                     e.getClass().getSimpleName());
        }
    }

    @Override
    public boolean multiReaders() {
        return true;
    }

    @Override
    protected List<Readable> scanReadables() throws IOException {
        try {
            return this.scanFiles();
        } catch (IOException e) {
            throw new IOException(String.format("Failed to list files for %s (%s)", this.source().description(),
                                                e.getClass().getSimpleName()));
        } catch (ScanValidationException e) {
            throw e;
        } catch (RuntimeException e) {
            throw new LoadException("Failed to list files for %s (%s)", this.source().description(),
                                    e.getClass().getSimpleName());
        }
    }

    private List<Readable> scanFiles() throws IOException {
        Path path = new Path(this.source().path());
        FileFilter filter = this.source().filter();
        List<Path> paths = new ArrayList<>();
        FileStatus status = this.hdfs.getFileStatus(path);
        String inputPath = status.isFile() ? null : this.source().path();
        if (status.isFile()) {
            if (!filter.reserved(path.getName())) {
                throw new ScanValidationException("Check the path name and file extensions for %s. " +
                                                  "At least one file must match the filter.",
                                                  this.source().description());
            }
            paths.add(path);
        } else {
            assert status.isDirectory();
            FileStatus[] statuses = this.hdfs.listStatus(path);
            Path[] subPaths = FileUtil.stat2Paths(statuses);
            for (Path subPath : subPaths) {
                FileStatus subStatus = this.hdfs.getFileStatus(subPath);
                if (subStatus.isFile() && this.isReservedFile(subPath)) {
                    paths.add(subPath);
                }
                if (subStatus.isDirectory()) {
                    for (Path dirSubPath : this.listDirWithFilter(subPath)) {
                        if (this.isReservedFile(dirSubPath)) {
                            paths.add(dirSubPath);
                        }
                    }
                }
            }
        }
        // Match the relative-name order FileReader.split() uses for the readers.
        paths.sort(Comparator.comparing(file -> HDFSFile.relativeName(file, inputPath)));
        List<Readable> readables = new ArrayList<>(paths.size());
        for (Path file : paths) {
            readables.add(new HDFSFile(this.hdfs, file, inputPath, readables.size() + 1));
        }
        return readables;
    }

    private boolean isReservedFile(Path path) throws IOException {
        FileStatus status = this.hdfs.getFileStatus(path);
        FileFilter filter = this.source().filter();

        if (status.getLen() > 0 && filter.reserved(path.getName())) {
            return true;
        }
        return false;
    }

    private List<Path> listDirWithFilter(Path dir) throws IOException {
        DirFilter dirFilter = this.source().dirFilter();
        List<Path> files  = new ArrayList<>();
        FileStatus status = this.hdfs.getFileStatus(dir);

        if (status.isFile()) {
            files.add(dir);
        }

        if (status.isDirectory() && dirFilter.reserved(dir.getName())) {
            FileStatus[] statuses = this.hdfs.listStatus(dir);
            Path[] subPaths = FileUtil.stat2Paths(statuses);
            if (subPaths == null) {
                throw new ScanValidationException("Could not list a directory for %s. Check access to the directory.",
                                                  this.source().description());
            }
            for (Path subFile : subPaths) {
                if (this.hdfs.getFileStatus(subFile).isFile()) {
                    files.add(subFile);
                }
                if (this.hdfs.getFileStatus(subFile).isDirectory()) {
                    files.addAll(this.listDirWithFilter(subFile));
                }
            }
        }

        return files;
    }

    @Override
    protected FileLineFetcher createLineFetcher() {
        if (Compression.ORC == this.source().compression()) {
            return new OrcFileLineFetcher(this.source(), this.conf);
        } else if (Compression.PARQUET == this.source().compression()) {
            return new ParquetFileLineFetcher(this.source(), this.conf);
        } else {
            return new FileLineFetcher(this.source());
        }
    }

    private Configuration loadConfiguration() {
        Configuration conf = new Configuration();
        conf.addResource(new Path(this.source().coreSitePath()));
        if (this.source().hdfsSitePath() != null) {
            conf.addResource(new Path(this.source().hdfsSitePath()));
        }
        return conf;
    }

    private static final class ScanValidationException extends LoadException {

        private static final long serialVersionUID = 1L;

        private ScanValidationException(String message, String source) {
            super(message, source);
        }
    }

    private static class HDFSFile implements Readable {

        private final FileSystem hdfs;
        private final Path path;
        private final String inputPath;
        private final int fileNumber;

        private HDFSFile(FileSystem hdfs, Path path, String inputPath, int fileNumber) {
            this.hdfs = hdfs;
            this.path = path;
            this.inputPath = inputPath;
            this.fileNumber = fileNumber;
        }

        @Override
        public int diagnosticFileNumber() {
            return this.fileNumber;
        }

        public FileSystem hdfs() {
            return this.hdfs;
        }

        @Override
        public String name() {
            return relativeName(this.path, this.inputPath);
        }

        private static String relativeName(Path path, String inputPath) {
            if (!StringUtils.isEmpty(inputPath) &&
                Paths.get(inputPath).isAbsolute()) {
                String strPath = path.toUri().getPath();
                return Paths.get(inputPath)
                            .relativize(Paths.get(strPath)).toString();
            }

            return path.getName();
        }

        @Override
        public Path path() {
            return this.path;
        }

        @Override
        public InputStream open() throws IOException {
            try {
                return this.hdfs.open(this.path);
            } catch (IOException e) {
                throw new IOException(String.format("Failed to open %s (%s)", this, e.getClass().getSimpleName()));
            } catch (RuntimeException e) {
                throw new LoadException("Failed to open %s (%s)", this, e.getClass().getSimpleName());
            }
        }

        @Override
        public InputItemProgress inputItemProgress() {
            String name = this.path.getName();
            long timestamp;
            try {
                timestamp = this.hdfs.getFileStatus(this.path)
                                     .getModificationTime();
            } catch (IOException | RuntimeException e) {
                throw new LoadException("Failed to get last modified time for %s (%s)", this,
                                        e.getClass().getSimpleName());
            }
            byte[] bytes;
            try {
                FileChecksum checksum = this.hdfs.getFileChecksum(this.path);
                bytes = checksum == null ? null : checksum.getBytes();
            } catch (IOException | RuntimeException e) {
                throw new LoadException("Failed to calculate checksum for %s (%s)", this,
                                        e.getClass().getSimpleName());
            }
            if (bytes == null) {
                throw new LoadException("The checksum of %s is null", this);
            }
            String checkSum = new String(bytes, Constants.CHARSET);
            return new FileItemProgress(name, timestamp, checkSum, 0L);
        }

        @Override
        public String toString() {
            String endpoint = SourceEndpoint.hostAndPort(this.path.toUri().toString());
            return String.format("HDFS(endpoint=%s, file #%s)", endpoint, this.fileNumber);
        }
    }
}
