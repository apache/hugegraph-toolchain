/*
 *
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with this
 * work for additional information regarding copyright ownership. The ASF
 * licenses this file to You under the Apache License, Version 2.0 (the
 * "License"); you may not use this file except in compliance with the
 * License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.controller.schema;

import static org.mockito.ArgumentMatchers.any;
import static org.mockito.Mockito.doAnswer;
import static org.mockito.Mockito.doReturn;
import static org.mockito.Mockito.mock;
import static org.mockito.Mockito.spy;
import static org.mockito.Mockito.verify;
import static org.mockito.Mockito.when;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.Map;

import org.junit.Test;
import org.springframework.http.MediaType;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.test.web.servlet.setup.MockMvcBuilders;

import com.fasterxml.jackson.databind.ObjectMapper;

import groovy.lang.Binding;
import groovy.lang.GroovyShell;
import org.apache.hugegraph.HugeGraph;
import org.apache.hugegraph.api.gremlin.GremlinRequest;
import org.apache.hugegraph.backend.tx.ISchemaTransaction;
import org.apache.hugegraph.common.Constant;
import org.apache.hugegraph.driver.GremlinManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.schema.builder.PropertyKeyBuilder;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.constant.WriteType;
import org.apache.hugegraph.structure.schema.PropertyKey;

public class SchemaGroovyRoundTripTest {

    @Test
    public void shouldReplayDownloadedStructuredSchemaUsingServerBuilders() throws Exception {
        SchemaManager source = mock(SchemaManager.class);
        PropertyKey metadata = new PropertyKey.BuilderImpl("metadata", source)
                               .dataType(DataType.OBJECT).build();
        PropertyKey score = new PropertyKey.BuilderImpl("score", source)
                            .asInt().writeType(WriteType.OLAP_RANGE).build();
        when(source.getGroovySchema()).thenReturn("");
        when(source.getPropertyKeys()).thenReturn(List.of(score, metadata));

        HugeGraph target = mock(HugeGraph.class);
        org.apache.hugegraph.schema.SchemaManager targetSchema =
                mock(org.apache.hugegraph.schema.SchemaManager.class);
        when(target.schema()).thenReturn(targetSchema);
        ISchemaTransaction transaction = mock(ISchemaTransaction.class);
        PropertyKeyBuilder targetMetadata = spy(new PropertyKeyBuilder(transaction, target, "metadata"));
        PropertyKeyBuilder targetScore = spy(new PropertyKeyBuilder(transaction, target, "score"));
        when(targetSchema.propertyKey("metadata")).thenReturn(targetMetadata);
        when(targetSchema.propertyKey("score")).thenReturn(targetScore);
        // Run the real builder methods and stub only persistence on the destination graph.
        doReturn(null).when(targetMetadata).create();
        doReturn(null).when(targetScore).create();
        GroovyShell shell = new GroovyShell(new Binding(Map.of("graph", target)));
        GremlinManager gremlin = mock(GremlinManager.class);
        doAnswer(call -> {
            GremlinRequest request = call.getArgument(0);
            shell.evaluate(request.gremlin);
            return null;
        }).when(gremlin).execute(any(GremlinRequest.class));
        when(gremlin.gremlin(any(String.class))).thenAnswer(
                call -> new GremlinRequest.Builder(call.getArgument(0), gremlin));

        HugeClient client = mock(HugeClient.class);
        when(client.schema()).thenReturn(source);
        when(client.gremlin()).thenReturn(gremlin);
        SchemaController controller = new SchemaController() {
            @Override
            protected HugeClient authClient(String graphSpace, String graph) {
                return client;
            }

            @Override
            protected HugeClient authGremlinClient(String graphSpace, String graph) {
                return client;
            }
        };
        MockMvc mvc = MockMvcBuilders.standaloneSetup(controller).build();
        String endpoint = Constant.API_VERSION + "graphspaces/DEFAULT/graphs/replay/schema/groovy";
        byte[] downloaded = mvc.perform(get(endpoint + "/export"))
                               .andExpect(status().isOk()).andReturn()
                               .getResponse().getContentAsByteArray();
        byte[] payload = new ObjectMapper().writeValueAsBytes(
                Map.of("schema-groovy", new String(downloaded, StandardCharsets.UTF_8)));
        mvc.perform(post(endpoint).contentType(MediaType.APPLICATION_JSON).content(payload))
           .andExpect(status().isOk());

        verify(targetMetadata).dataType(org.apache.hugegraph.type.define.DataType.OBJECT);
        verify(targetMetadata).create();
        verify(targetScore).writeType(org.apache.hugegraph.type.define.WriteType.OLAP_RANGE);
        verify(targetScore).create();
    }
}
