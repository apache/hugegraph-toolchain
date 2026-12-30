/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0 (the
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

package org.apache.hugegraph.unit;

import java.util.HashSet;
import java.util.Set;

import org.apache.hugegraph.api.gremlin.GremlinRequest;
import org.apache.hugegraph.controller.graph.SampleGraphController;
import org.apache.hugegraph.driver.GremlinManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.testutil.Assert;
import org.apache.tinkerpop.gremlin.process.traversal.dsl.graph.GraphTraversalSource;
import org.apache.tinkerpop.gremlin.process.traversal.dsl.graph.__;
import org.apache.tinkerpop.gremlin.structure.T;
import org.apache.tinkerpop.gremlin.tinkergraph.structure.TinkerGraph;
import org.codehaus.groovy.control.CompilerConfiguration;
import org.codehaus.groovy.control.customizers.ImportCustomizer;
import org.junit.Test;
import org.mockito.Mockito;

import groovy.lang.Binding;
import groovy.lang.GroovyShell;

public class SampleGraphReplayIT {

    @Test
    public void testLoaderReplay() throws Exception {
        assertSampleReplay("loader", 8, 6);
    }

    @Test
    public void testHlmReplay() throws Exception {
        assertSampleReplay("hlm", 14, 15);
    }

    @Test
    public void testRankReplay() throws Exception {
        assertSampleReplay("rank", 14, 15);
    }

    private static void assertSampleReplay(String dataset, int vertexCount,
                                           int edgeCount) throws Exception {
        HugeClient client = Mockito.mock(HugeClient.class);
        GremlinManager gremlin = Mockito.mock(GremlinManager.class);
        SchemaManager schema = Mockito.mock(SchemaManager.class, Mockito.RETURNS_DEEP_STUBS);
        Mockito.when(client.schema()).thenReturn(schema);
        Mockito.when(client.gremlin()).thenReturn(gremlin);
        Mockito.when(gremlin.gremlin(Mockito.anyString()))
               .thenAnswer(invocation -> new GremlinRequest.Builder(
                       invocation.getArgument(0), gremlin));

        try (TinkerGraph graph = TinkerGraph.open();
             GraphTraversalSource traversal = graph.traversal()) {
            Binding bindings = new Binding();
            bindings.setVariable("g", traversal);
            ImportCustomizer imports = new ImportCustomizer()
                    .addImports(T.class.getName()).addStaticStars(__.class.getName());
            CompilerConfiguration config = new CompilerConfiguration()
                    .addCompilationCustomizers(imports);
            GroovyShell scripts = new GroovyShell(bindings, config);
            Mockito.doAnswer(invocation -> {
                GremlinRequest request = invocation.getArgument(0);
                scripts.evaluate(request.gremlin);
                return null;
            }).when(gremlin).execute(Mockito.any(GremlinRequest.class));

            SampleGraphController controller = new TestController(client);
            controller.load("DEFAULT", "hugegraph", dataset);
            Set<Object> vertices = new HashSet<>(traversal.V().id().toList());
            Set<Object> edges = new HashSet<>(traversal.E().id().toList());
            Assert.assertEquals(vertexCount, vertices.size());
            Assert.assertEquals(edgeCount, edges.size());

            controller.load("DEFAULT", "hugegraph", dataset);
            Assert.assertEquals(vertices, new HashSet<>(traversal.V().id().toList()));
            Assert.assertEquals(edges, new HashSet<>(traversal.E().id().toList()));
        }
    }

    private static class TestController extends SampleGraphController {

        private final HugeClient client;

        TestController(HugeClient client) {
            this.client = client;
        }

        @Override
        protected HugeClient authGremlinClient(String graphSpace, String graph) {
            return this.client;
        }
    }
}
