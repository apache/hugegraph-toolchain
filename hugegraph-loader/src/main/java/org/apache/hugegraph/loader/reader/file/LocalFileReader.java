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

package org.apache.hugegraph.loader.reader.file;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.ArrayList;
import java.util.List;
import java.util.zip.CRC32;
import java.util.zip.CheckedInputStream;

import org.apache.commons.io.FileUtils;
import org.apache.hadoop.fs.Path;

import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.loader.progress.FileItemProgress;
import org.apache.hugegraph.loader.progress.InputItemProgress;
import org.apache.hugegraph.loader.reader.Readable;
import org.apache.hugegraph.loader.source.InputSource;
import org.apache.hugegraph.loader.source.file.Compression;
import org.apache.hugegraph.loader.source.file.FileFilter;
import org.apache.hugegraph.loader.source.file.FileSource;
import com.google.common.collect.ImmutableSet;

public class LocalFileReader extends FileReader {

    public LocalFileReader(FileSource source) {
        super(source);
    }

    @Override
    public FileReader newFileReader(InputSource source, Readable readable) {
        LocalFileReader reader = new LocalFileReader((FileSource) source);
        reader.readables(ImmutableSet.of(readable).iterator());
        return reader;
    }

    public boolean hasReadableFiles() {
        List<File> files;
        try {
            files = this.scanFiles();
        } catch (LoadException unavailable) {
            return false;
        }
        return !files.isEmpty() && files.stream().allMatch(file -> file.isFile() && file.canRead());
    }

    @Override
    protected List<Readable> scanReadables() {
        List<Readable> readables = new ArrayList<>();
        for (File file : this.scanFiles()) {
            readables.add(new LocalFile(file));
        }
        return readables;
    }

    private List<File> scanFiles() {
        File file = FileUtils.getFile(this.source().path());
        checkExistAndReadable(file);

        FileFilter filter = this.source().filter();
        List<File> files = new ArrayList<>();
        if (file.isFile()) {
            if (!filter.reserved(file.getName())) {
                throw new LoadException("Please check file name and extensions, ensure that " +
                                        "at least one file is available for reading");
            }
            files.add(file);
        } else {
            assert file.isDirectory();
            File[] subFiles = file.listFiles();
            if (subFiles == null) {
                throw new LoadException("Error while listing the files of " +
                                        "path '%s'", file);
            }
            for (File subFile : subFiles) {
                if (filter.reserved(subFile.getName())) {
                    files.add(subFile);
                }
            }
        }
        return files;
    }

    @Override
    protected FileLineFetcher createLineFetcher() {
        if (Compression.ORC == this.source().compression()) {
            return new OrcFileLineFetcher(this.source());
        } else if (Compression.PARQUET == this.source().compression()) {
            return new ParquetFileLineFetcher(this.source());
        } else {
            return new FileLineFetcher(this.source());
        }
    }

    private static void checkExistAndReadable(File file) {
        if (!file.exists()) {
            throw new LoadException("Please ensure the file or directory " +
                                    "exists: '%s'", file);
        }
        if (!file.canRead()) {
            throw new LoadException("Please ensure the file or directory " +
                                    "is readable: '%s'", file);
        }
    }

    public boolean multiReaders() {
        return true;
    }

    private static class LocalFile implements Readable {

        private final File file;

        public LocalFile(File file) {
            this.file = file;
        }

        public File file() {
            return this.file;
        }

        @Override
        public String name() {
            return this.file.getName();
        }

        @Override
        public Path path() {
            return new Path(this.file().getPath());
        }

        @Override
        public InputStream open() throws IOException {
            return new FileInputStream(this.file);
        }

        @Override
        public InputItemProgress inputItemProgress() {
            String name = this.file.getName();
            long timestamp = this.file.lastModified();
            CRC32 checksum = new CRC32();
            try (InputStream input = new CheckedInputStream(this.open(), checksum)) {
                input.transferTo(OutputStream.nullOutputStream());
            } catch (IOException e) {
                throw new LoadException("Failed to calculate checksum for " +
                                        "local file '%s'", e, this.file);
            }
            return new FileItemProgress(name, timestamp, Long.toString(checksum.getValue()), 0L);
        }

        @Override
        public String toString() {
            return "FILE: " + this.file;
        }
    }
}
