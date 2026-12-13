/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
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

import java.util.List;

import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.driver.SchemaManager;
import org.apache.hugegraph.entity.schema.EdgeLabelUpdateEntity;
import org.apache.hugegraph.entity.schema.LabelUpdateEntity;
import org.apache.hugegraph.entity.schema.PropertyIndex;
import org.apache.hugegraph.entity.schema.SchemaType;
import org.apache.hugegraph.entity.schema.VertexLabelUpdateEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.service.schema.EdgeLabelService;
import org.apache.hugegraph.service.schema.PropertyIndexService;
import org.apache.hugegraph.service.schema.VertexLabelService;
import org.apache.hugegraph.structure.constant.IndexType;
import org.apache.hugegraph.structure.schema.EdgeLabel;
import org.apache.hugegraph.structure.schema.IndexLabel;
import org.apache.hugegraph.structure.schema.VertexLabel;
import org.junit.Assert;
import org.junit.Before;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.junit.runners.Parameterized;
import org.mockito.Mockito;
import org.springframework.test.util.ReflectionTestUtils;

@RunWith(Parameterized.class)
public class LabelIndexOwnershipTest {

    private static final String EDITED_LABEL = "edited";
    private static final String OWNED_INDEX = "owned";
    private static final String OTHER_INDEX = "other";

    private final boolean vertex;
    private final HugeClient client = Mockito.mock(HugeClient.class);
    private final SchemaManager schema = Mockito.mock(SchemaManager.class);
    private final PropertyIndexService indexes = Mockito.mock(PropertyIndexService.class);

    @Parameterized.Parameters(name = "{0}")
    public static Object[][] labelTypes() {
        return new Object[][]{{SchemaType.VERTEX_LABEL}, {SchemaType.EDGE_LABEL}};
    }

    public LabelIndexOwnershipTest(SchemaType labelType) {
        this.vertex = labelType.isVertexLabel();
    }

    @Before
    public void configureClient() {
        Mockito.when(this.client.schema()).thenReturn(this.schema);
        Mockito.when(this.schema.vertexLabel(EDITED_LABEL))
               .thenAnswer(call -> new VertexLabel.BuilderImpl(EDITED_LABEL, this.schema));
        Mockito.when(this.schema.edgeLabel(EDITED_LABEL))
               .thenAnswer(call -> new EdgeLabel.BuilderImpl(EDITED_LABEL, this.schema));
        Mockito.when(this.schema.indexLabel(Mockito.anyString()))
               .thenAnswer(call -> new IndexLabel.BuilderImpl(call.getArgument(0), this.schema));
    }

    @Test
    public void testRejectsIndexOwnedByAnotherLabel() {
        IndexLabel other = this.index(OTHER_INDEX, this.vertex, "different");
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(other));

        this.assertRejected(this.updateRequest(List.of(OTHER_INDEX)),
                            "remove-index-unexisted", OTHER_INDEX);
    }

    @Test
    public void testRejectsIndexOwnedByOtherLabelTypeWithSameName() {
        IndexLabel other = this.index(OTHER_INDEX, !this.vertex, EDITED_LABEL);
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(other));

        this.assertRejected(this.updateRequest(List.of(OTHER_INDEX)),
                            "remove-index-unexisted", OTHER_INDEX);
    }

    @Test
    public void testRejectsMixedRemovalBeforeApplyingAnyChanges() {
        IndexLabel own = this.index(OWNED_INDEX, this.vertex, EDITED_LABEL);
        IndexLabel other = this.index(OTHER_INDEX, this.vertex, "different");
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(own, other));
        LabelUpdateEntity request = this.updateRequest(List.of(OWNED_INDEX, OTHER_INDEX));
        request.setAppendPropertyIndexes(List.of(newIndex("new_index")));

        this.assertRejected(request, "remove-index-unexisted", OTHER_INDEX);
    }

    @Test
    public void testPreservesMissingIndexError() {
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of());

        this.assertRejected(this.updateRequest(List.of("missing")),
                            "remove-index-unexisted", "missing");
    }

    @Test
    public void testAllowsRemovalOfSameOwnerIndex() {
        IndexLabel own = this.index(OWNED_INDEX, this.vertex, EDITED_LABEL);
        IndexLabel other = this.index(OTHER_INDEX, this.vertex, "different");
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(own, other));

        this.applyUpdate(this.updateRequest(List.of(OWNED_INDEX)));

        this.verifyAppend();
        Mockito.verify(this.indexes).removeBatch(List.of(OWNED_INDEX), this.client);
    }

    @Test
    public void testAllowsOmittedRemovalList() {
        this.assertAllowsNoRemoval(null);
    }

    @Test
    public void testAllowsEmptyRemovalList() {
        this.assertAllowsNoRemoval(List.of());
    }

    @Test
    public void testStillRejectsGraphWideDuplicateIndexNameOnAddition() {
        IndexLabel other = this.index(OTHER_INDEX, !this.vertex, "different");
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(other));
        LabelUpdateEntity request = this.updateRequest(null);
        request.setAppendPropertyIndexes(List.of(newIndex(OTHER_INDEX)));

        this.assertRejected(request, "append-index-existed", OTHER_INDEX);
    }

    private void assertAllowsNoRemoval(List<String> removals) {
        IndexLabel other = this.index(OTHER_INDEX, this.vertex, "different");
        Mockito.when(this.schema.getIndexLabels()).thenReturn(List.of(other));

        this.applyUpdate(this.updateRequest(removals));

        this.verifyAppend();
        Mockito.verify(this.indexes, Mockito.never()).removeBatch(
                Mockito.argThat(names -> names != null && !names.isEmpty()),
                Mockito.same(this.client));
    }

    private void assertRejected(LabelUpdateEntity request, String reason, String indexName) {
        try {
            this.applyUpdate(request);
            Assert.fail("Expected index validation to reject the update");
        } catch (ExternalException error) {
            String kind = this.vertex ? "vertexlabel" : "edgelabel";
            Assert.assertEquals("schema." + kind + ".update." + reason, error.getMessage());
            Assert.assertEquals(400, error.status());
            Assert.assertArrayEquals(new Object[]{EDITED_LABEL, indexName}, error.args());
        }
        Mockito.verify(this.schema, Mockito.never()).appendVertexLabel(Mockito.any());
        Mockito.verify(this.schema, Mockito.never()).appendEdgeLabel(Mockito.any());
        Mockito.verifyNoInteractions(this.indexes);
    }

    private IndexLabel index(String name, boolean onVertex, String owner) {
        return new IndexLabel.BuilderImpl(name, this.schema)
                .on(onVertex, owner).by("code").secondary().build();
    }

    private static PropertyIndex newIndex(String name) {
        return PropertyIndex.builder().name(name).type(IndexType.SECONDARY)
                            .fields(List.of("code")).build();
    }

    private LabelUpdateEntity updateRequest(List<String> removals) {
        LabelUpdateEntity request = this.vertex ? new VertexLabelUpdateEntity() :
                                    new EdgeLabelUpdateEntity();
        request.setName(EDITED_LABEL);
        request.setRemovePropertyIndexes(removals);
        return request;
    }

    private void applyUpdate(LabelUpdateEntity request) {
        if (this.vertex) {
            VertexLabelService service = new VertexLabelService();
            ReflectionTestUtils.setField(service, "piService", this.indexes);
            service.update((VertexLabelUpdateEntity) request, this.client);
        } else {
            EdgeLabelService service = new EdgeLabelService();
            ReflectionTestUtils.setField(service, "piService", this.indexes);
            service.update((EdgeLabelUpdateEntity) request, this.client);
        }
    }

    private void verifyAppend() {
        if (this.vertex) {
            Mockito.verify(this.schema).appendVertexLabel(Mockito.any());
        } else {
            Mockito.verify(this.schema).appendEdgeLabel(Mockito.any());
        }
    }
}
