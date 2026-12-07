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

package org.apache.hugegraph.loader.filter;

import java.util.LinkedHashMap;
import java.util.Map;

import org.apache.hugegraph.structure.GraphElement;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;

public class ElementLimitFilter implements ElementParser {

    private static final int LRU_CAPACITY = 100_000;

    private final long limit;
    private final Map<Object, Long> counts;

    public ElementLimitFilter(long limit) {
        this.limit = limit;
        this.counts = new LinkedHashMap<>(16, 0.75f, true) {
            @Override
            protected boolean removeEldestEntry(Map.Entry<Object, Long> eldest) {
                return this.size() > LRU_CAPACITY;
            }
        };
    }

    @Override
    public boolean parse(GraphElement element) {
        if (element instanceof Vertex) {
            return true;
        }
        Edge edge = (Edge) element;
        Object source = edge.sourceId();
        Object target = edge.targetId();
        boolean selfLoop = source.equals(target);
        synchronized (this.counts) {
            // Check both endpoints before admitting the record and charging either one.
            long sourceCount = this.counts.getOrDefault(source, 0L);
            long targetCount = selfLoop ? sourceCount : this.counts.getOrDefault(target, 0L);
            if (sourceCount >= this.limit || targetCount >= this.limit) {
                return false;
            }
            this.counts.put(source, sourceCount + 1L);
            if (!selfLoop) {
                this.counts.put(target, targetCount + 1L);
            }
            return true;
        }
    }

}
