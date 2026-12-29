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
import java.util.StringJoiner;

public final class SourceEndpoint {

    private static final String UNAVAILABLE = "unavailable";

    private SourceEndpoint() {
    }

    public static String hostAndPort(String address) {
        if (address == null) {
            return UNAVAILABLE;
        }
        try {
            return hostAndPort(new URI(address));
        } catch (URISyntaxException ignored) {
            return UNAVAILABLE;
        }
    }

    public static String peers(String addresses) {
        return peers(addresses, false);
    }

    public static String kafkaBootstrapServers(String addresses) {
        return peers(addresses, true);
    }

    private static String peers(String addresses, boolean kafkaBootstrap) {
        if (addresses == null) {
            return UNAVAILABLE;
        }
        // Match Kafka's bootstrap list whitespace handling without changing other sources.
        String[] values = kafkaBootstrap ? addresses.trim().split("\\s*,\\s*", -1) : addresses.split(",", -1);
        StringJoiner endpoints = new StringJoiner(",");
        try {
            for (String value : values) {
                if (kafkaBootstrap && value.isEmpty()) {
                    continue;
                }
                String address = kafkaBootstrap ? value : value.trim();
                URI uri = new URI(address.contains("://") || address.startsWith("//") ? address : "//" + address);
                // A comma in a URI component may be data rather than a peer separator.
                if (uri.getHost() == null || (values.length > 1 &&
                    (uri.getRawUserInfo() != null || !uri.getRawPath().isEmpty() ||
                     uri.getRawQuery() != null || uri.getRawFragment() != null))) {
                    return UNAVAILABLE;
                }
                endpoints.add(hostAndPort(uri));
            }
        } catch (URISyntaxException ignored) {
            return UNAVAILABLE;
        }
        return endpoints.length() == 0 ? UNAVAILABLE : endpoints.toString();
    }

    private static String hostAndPort(URI uri) {
        String host = uri.getHost();
        if (host == null) {
            return UNAVAILABLE;
        }
        return uri.getPort() < 0 ? host : host + ":" + uri.getPort();
    }
}
