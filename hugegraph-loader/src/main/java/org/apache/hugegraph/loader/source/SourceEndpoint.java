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

package org.apache.hugegraph.loader.source;

import java.net.URI;
import java.net.URISyntaxException;
import java.util.Arrays;
import java.util.stream.Collectors;

public final class SourceEndpoint {

    private SourceEndpoint() {
    }

    public static String hostAndPort(String address) {
        if (address == null) {
            return "unavailable";
        }
        try {
            URI uri = new URI(address);
            String host = uri.getHost();
            if (host == null) {
                return "unavailable";
            }
            return uri.getPort() < 0 ? host : host + ":" + uri.getPort();
        } catch (URISyntaxException ignored) {
            return "unavailable";
        }
    }

    public static String peers(String addresses) {
        if (addresses == null) {
            return "unavailable";
        }
        return Arrays.stream(addresses.split(",", -1))
                     .map(String::trim)
                     .map(address -> address.contains("://") ? address : "//" + address)
                     .map(SourceEndpoint::hostAndPort)
                     .collect(Collectors.joining(","));
    }
}
