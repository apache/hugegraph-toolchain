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

package org.apache.hugegraph.util;

import java.io.File;
import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;

import org.apache.hugegraph.exception.InternalException;

public final class FileUtil {

    public static long countLines(String path) {
        return countLines(new File(path));
    }

    public static long countLines(File file) {
        if (!file.exists()) {
            throw new IllegalArgumentException(String.format(
                      "The file %s doesn't exist", file));
        }
        try (FileInputStream input = new FileInputStream(file)) {
            return countLines(input, input.getChannel().size());
        } catch (IOException e) {
            throw new InternalException("Failed to count lines of file %s",
                                        e, file);
        }
    }

    static long countLines(InputStream input, long remaining) throws IOException {
        byte[] buffer = new byte[16 * 1024];
        long lines = 0L;
        int lastByte = -1;
        while (remaining > 0L) {
            int size = input.read(buffer, 0, (int) Math.min(buffer.length, remaining));
            if (size <= 0) {
                break;
            }
            for (int i = 0; i < size; i++) {
                if (buffer[i] == '\n') {
                    lines++;
                }
            }
            lastByte = Byte.toUnsignedInt(buffer[size - 1]);
            remaining -= size;
        }
        // Count a final nonempty line even if it does not end with a newline.
        return lastByte >= 0 && lastByte != '\n' ? lines + 1L : lines;
    }
}
