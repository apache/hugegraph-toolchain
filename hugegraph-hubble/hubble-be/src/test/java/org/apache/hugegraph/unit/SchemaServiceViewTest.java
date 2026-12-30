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
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package org.apache.hugegraph.unit;

import java.util.Collections;
import java.util.List;
import java.util.Map;

import org.junit.Assert;
import org.junit.Test;
import org.mockito.Mockito;
import org.springframework.context.annotation.AnnotationConfigApplicationContext;

import org.apache.hugegraph.config.HugeConfig;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.entity.schema.Property;
import org.apache.hugegraph.entity.schema.PropertyKeyEntity;
import org.apache.hugegraph.entity.schema.VertexLabelEntity;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.service.schema.EdgeLabelService;
import org.apache.hugegraph.service.schema.PropertyIndexService;
import org.apache.hugegraph.service.schema.PropertyKeyService;
import org.apache.hugegraph.service.schema.SchemaService;
import org.apache.hugegraph.service.schema.VertexLabelService;
import org.apache.hugegraph.structure.constant.Cardinality;
import org.apache.hugegraph.structure.constant.DataType;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.schema.PropertyKey;
import org.apache.hugegraph.structure.schema.VertexLabel;

public class SchemaServiceViewTest {

    @Test
    public void testSchemaAggregationDoesNotInheritResourceBeans() {
        try (AnnotationConfigApplicationContext context = new AnnotationConfigApplicationContext()) {
            context.getDefaultListableBeanFactory().setAllowCircularReferences(false);
            context.registerBean(HugeConfig.class, () -> Mockito.mock(HugeConfig.class));
            context.register(SchemaService.class, PropertyKeyService.class, PropertyIndexService.class,
                             VertexLabelService.class, EdgeLabelService.class);
            context.refresh();

            Assert.assertEquals(1, context.getBeansOfType(SchemaService.class).size());
            Assert.assertNotNull(context.getBean(PropertyKeyService.class));
            Assert.assertNotNull(context.getBean(VertexLabelService.class));
            Assert.assertNotNull(context.getBean(EdgeLabelService.class));

            HugeClient client = Mockito.mock(HugeClient.class);
            SchemaManager schema = Mockito.mock(SchemaManager.class);
            PropertyKey key = new PropertyKey.BuilderImpl("name", null)
                                             .dataType(DataType.TEXT)
                                             .cardinality(Cardinality.SINGLE)
                                             .build();
            VertexLabel vertex = new VertexLabel.BuilderImpl("person", null)
                                                .usePrimaryKeyId()
                                                .properties("name").primaryKeys("name")
                                                .enableLabelIndex(true).build();
            Mockito.when(client.schema()).thenReturn(schema);
            Mockito.when(schema.getPropertyKeys()).thenReturn(List.of(key));
            Mockito.when(schema.getPropertyKeys(List.of("name"))).thenReturn(List.of(key));
            Mockito.when(schema.getVertexLabels()).thenReturn(List.of(vertex));
            Mockito.when(schema.getEdgeLabels()).thenReturn(List.of());
            Mockito.when(schema.getIndexLabels()).thenReturn(List.of());

            SchemaService.SchemaView view = context.getBean(SchemaService.class).getSchemaView(client);
            Assert.assertEquals(1, view.getVertices().size());
            Assert.assertEquals(Map.of("name", "text"), view.getVertices().get(0).get("properties"));
            Assert.assertEquals(List.of("name"), view.getVertices().get(0).get("primary_keys"));
            Mockito.verify(schema).getPropertyKeys(List.of("name"));
        }
    }

    @Test
    public void testGetSchemaViewReturnsVertexPropertyTypes() {
        PropertyKeyEntity name = PropertyKeyEntity.builder()
                                                  .name("name")
                                                  .dataType(DataType.TEXT)
                                                  .cardinality(Cardinality.SINGLE)
                                                  .build();
        VertexLabelEntity person = VertexLabelEntity.builder()
                                                     .name("person")
                                                     .idStrategy(IdStrategy.PRIMARY_KEY)
                                                     .primaryKeys(Collections.singletonList(
                                                             "name"))
                                                     .properties(Collections.singleton(
                                                             new Property(
                                                                     "name", false,
                                                                     DataType.TEXT,
                                                                     Cardinality.SINGLE)))
                                                     .build();
        SchemaService service = service(Collections.singletonList(name),
                                        Collections.singletonList(person));

        SchemaService.SchemaView view = service.getSchemaView(
                                                Mockito.mock(HugeClient.class));

        Assert.assertEquals(1, view.getVertices().size());
        Map<String, Object> vertex = view.getVertices().get(0);
        Assert.assertEquals("person", vertex.get("id"));
        Assert.assertEquals(Collections.singletonList("name"),
                            vertex.get("primary_keys"));
        Assert.assertEquals(Collections.singletonMap("name", "text"),
                            vertex.get("properties"));
        Assert.assertTrue(view.getEdges().isEmpty());
    }

    @Test
    public void testGetSchemaViewRejectsMissingPropertyKey() {
        VertexLabelEntity person = VertexLabelEntity.builder()
                                                     .name("person")
                                                     .idStrategy(IdStrategy.DEFAULT)
                                                     .properties(Collections.singleton(
                                                             new Property(
                                                                     "missing", true,
                                                                     DataType.TEXT,
                                                                     Cardinality.SINGLE)))
                                                     .build();
        SchemaService service = service(Collections.emptyList(),
                                        Collections.singletonList(person));

        org.apache.hugegraph.testutil.Assert.assertThrows(
                InternalException.class, () -> {
            service.getSchemaView(Mockito.mock(HugeClient.class));
        });
    }

    private static SchemaService service(List<PropertyKeyEntity> propertyKeys,
                                         List<VertexLabelEntity> vertexLabels)
                                         {
        PropertyKeyService pkService = Mockito.mock(PropertyKeyService.class);
        VertexLabelService vlService = Mockito.mock(VertexLabelService.class);
        EdgeLabelService elService = Mockito.mock(EdgeLabelService.class);
        Mockito.when(pkService.list(Mockito.any(HugeClient.class)))
               .thenReturn(propertyKeys);
        Mockito.when(vlService.list(Mockito.any(HugeClient.class)))
               .thenReturn(vertexLabels);
        Mockito.when(elService.list(Mockito.any(HugeClient.class)))
               .thenReturn(Collections.emptyList());

        return new SchemaService(pkService, vlService, elService);
    }
}
