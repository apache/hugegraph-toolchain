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

package org.apache.hugegraph.util;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.Arrays;

import org.junit.Assert;
import org.junit.Test;

public class FileLineCountTest {

    @Test
    public void testCountStopsAtEarlyEndOfStream() throws IOException {
        byte[] data = "only line\n".getBytes(StandardCharsets.UTF_8);
        Assert.assertEquals(1L, FileUtil.countLines(new ByteArrayInputStream(data), 1024L));
    }

    @Test
    public void testCountStopsAtOriginalLengthWhenStreamGrows() throws IOException {
        byte[] data = "first\nappended\n".getBytes(StandardCharsets.UTF_8);
        Assert.assertEquals(1L, FileUtil.countLines(new ByteArrayInputStream(data), 6L));
    }

    @Test
    public void testCountCanExceedIntegerRangeWithoutAllocatingALargeFile() throws IOException {
        long count = Integer.MAX_VALUE + 2L;
        InputStream input = new InputStream() {
            private long remaining = count;

            @Override
            public int read() {
                if (this.remaining == 0L) {
                    return -1;
                }
                this.remaining--;
                return '\n';
            }

            @Override
            public int read(byte[] buffer, int offset, int length) {
                if (this.remaining == 0L) {
                    return -1;
                }
                int size = (int) Math.min(this.remaining, length);
                Arrays.fill(buffer, offset, offset + size, (byte) '\n');
                this.remaining -= size;
                return size;
            }
        };
        Assert.assertEquals(count, FileUtil.countLines(input, count));
    }
}
