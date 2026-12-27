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

package org.apache.hugegraph.structure;

import java.lang.reflect.Method;
import java.lang.reflect.Modifier;
import java.util.ArrayList;
import java.util.Collection;
import java.util.Date;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;

import org.apache.hugegraph.structure.constant.GraphAttachable;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.util.E;
import org.apache.hugegraph.util.ReflectionUtil;

import com.fasterxml.jackson.annotation.JsonProperty;

public abstract class GraphElement extends Element implements GraphAttachable {

    private static final String BLOB_CLASS_NAME = "org.apache.hugegraph.util.Blob";

    private static final ClassValue<Method> BLOB_BYTES_METHOD = new ClassValue<>() {
        @Override
        protected Method computeValue(Class<?> type) {
            if (!Modifier.isPublic(type.getModifiers())) {
                return null;
            }
            try {
                Method method = type.getMethod("bytes");
                if (Modifier.isStatic(method.getModifiers()) ||
                    method.getReturnType() != byte[].class) {
                    return null;
                }
                return method;
            } catch (NoSuchMethodException e) {
                return null;
            }
        }
    };

    // Hold a graphManager object to call graphApi
    protected GraphManager manager;

    @JsonProperty("label")
    protected String label;
    @JsonProperty("type")
    protected String type;
    @JsonProperty("properties")
    protected Map<String, Object> properties;

    public GraphElement() {
        this.properties = new ConcurrentHashMap<>();
    }

    @Override
    public void attachManager(GraphManager manager) {
        this.manager = manager;
    }

    public String label() {
        return this.label;
    }

    @Override
    public String type() {
        return this.type;
    }

    protected boolean fresh() {
        return this.manager == null;
    }

    public Object property(String key) {
        return this.properties.get(key);
    }

    /**
     * Set a property on this element. {@code org.apache.hugegraph.util.Blob}
     * values (including elements inside a {@link List} or {@link Set}) are
     * unwrapped to their underlying {@code byte[]} so JSON serialization
     * encodes them as binary values matching {@code DataType.BLOB}.
     */
    public GraphElement property(String name, Object value) {
        E.checkArgumentNotNull(name, "property name");
        E.checkArgumentNotNull(value, "property value");

        Class<?> clazz = value.getClass();
        Object normalized = value;
        if (value instanceof List) {
            normalized = normalizeCollection((List<?>) value, false);
        } else if (value instanceof Set) {
            normalized = normalizeCollection((Set<?>) value, true);
        } else if (!isSupportedScalarType(clazz)) {
            E.checkArgument(isBlob(value),
                            "Invalid property value type: '%s'", clazz);
            normalized = extractBlobBytes(value);
        }

        this.properties.put(name, normalized);
        return this;
    }

    private static boolean isSupportedScalarType(Class<?> clazz) {
        return ReflectionUtil.isSimpleType(clazz) ||
               clazz.equals(UUID.class) ||
               clazz.equals(Date.class) ||
               clazz.equals(byte[].class);
    }

    private static boolean isBlobClass(Class<?> clazz) {
        return BLOB_CLASS_NAME.equals(clazz.getName());
    }

    private static boolean isBlob(Object value) {
        if (value == null) {
            return false;
        }
        Class<?> clazz = value.getClass();
        return isBlobClass(clazz) && BLOB_BYTES_METHOD.get(clazz) != null;
    }

    private static Object normalizeCollection(Collection<?> collection, boolean isSet) {
        boolean hasBlob = false;
        for (Object element : collection) {
            if (isBlob(element)) {
                hasBlob = true;
                break;
            }
        }
        if (!hasBlob) {
            return collection;
        }
        Collection<Object> normalized = isSet ? new LinkedHashSet<>(collection.size()) :
                                                new ArrayList<>(collection.size());
        for (Object element : collection) {
            normalized.add(isBlob(element) ? extractBlobBytes(element) : element);
        }
        return normalized;
    }

    private static byte[] extractBlobBytes(Object value) {
        Class<?> clazz = value.getClass();
        Method bytesMethod = BLOB_BYTES_METHOD.get(clazz);
        try {
            byte[] bytes = (byte[]) bytesMethod.invoke(value);
            E.checkArgument(bytes != null,
                            "The bytes of Blob property value can't be null");
            return bytes;
        } catch (ReflectiveOperationException e) {
            throw new IllegalArgumentException(
                    String.format("Failed to extract bytes from '%s'", clazz), e);
        }
    }

    public Map<String, Object> properties() {
        return this.properties;
    }

    protected abstract GraphElement setProperty(String key, Object value);

    public abstract GraphElement removeProperty(String key);

    public int sizeOfProperties() {
        return properties.size();
    }
}
