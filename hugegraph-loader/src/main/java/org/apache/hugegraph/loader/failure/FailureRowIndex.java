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

package org.apache.hugegraph.loader.failure;

import java.io.DataOutputStream;
import java.io.IOException;
import java.io.RandomAccessFile;
import java.nio.ByteBuffer;
import java.nio.CharBuffer;
import java.util.HashMap;
import java.util.Map;

/**
 * Keeps only the fingerprints and offsets in memory. Rows with the same
 * fingerprint link to earlier rows on disk and are compared by content.
 */
final class FailureRowIndex {

    private static final long NO_RECORD = -1L;
    private static final int HEADER_BYTES = Long.BYTES + Integer.BYTES;

    private final RandomAccessFile file;
    private final DataOutputStream appends;
    private final Map<Long, Long> heads = new HashMap<>();
    private final ByteBuffer bytes = ByteBuffer.allocate(8192);
    private final CharBuffer chars = this.bytes.asCharBuffer();
    private long end;
    private long flushedThrough;

    FailureRowIndex(RandomAccessFile file, DataOutputStream appends) {
        this.file = file;
        this.appends = appends;
    }

    boolean add(long fingerprint, String row) throws IOException {
        long head = this.heads.getOrDefault(fingerprint, NO_RECORD);
        if (head >= this.flushedThrough) {
            this.appends.flush();
            this.flushedThrough = this.end;
        }
        for (long offset = head; offset != NO_RECORD;) {
            this.file.seek(offset);
            this.file.readFully(this.bytes.array(), 0, HEADER_BYTES);
            offset = this.bytes.getLong(0);
            if (this.bytes.getInt(Long.BYTES) == row.length() && this.matches(row)) {
                return false;
            }
        }
        // The previous offset and character count precede the UTF-16 code units.
        this.appends.writeLong(head);
        this.appends.writeInt(row.length());
        for (int from = 0; from < row.length();) {
            int count = Math.min(this.chars.capacity(), row.length() - from);
            this.chars.clear();
            this.chars.put(row, from, from + count);
            this.appends.write(this.bytes.array(), 0, count * Character.BYTES);
            from += count;
        }
        this.heads.put(fingerprint, this.end);
        this.end += HEADER_BYTES + (long) row.length() * Character.BYTES;
        return true;
    }

    private boolean matches(String row) throws IOException {
        for (int from = 0; from < row.length();) {
            int count = Math.min(this.chars.capacity(), row.length() - from);
            this.file.readFully(this.bytes.array(), 0, count * Character.BYTES);
            this.chars.clear();
            for (int i = 0; i < count; i++) {
                if (this.chars.get() != row.charAt(from + i)) {
                    return false;
                }
            }
            from += count;
        }
        return true;
    }
}
