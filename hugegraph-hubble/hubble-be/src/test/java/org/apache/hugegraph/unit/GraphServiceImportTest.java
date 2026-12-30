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

package org.apache.hugegraph.unit;

import java.io.File;
import java.io.IOException;
import java.lang.reflect.Field;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.util.Collections;
import java.util.Locale;
import java.util.stream.Stream;

import ch.qos.logback.classic.Logger;
import ch.qos.logback.classic.spi.ILoggingEvent;
import ch.qos.logback.core.read.ListAppender;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.module.SimpleModule;
import org.apache.hugegraph.config.JacksonConfig;
import org.apache.commons.io.FileUtils;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;
import org.mockito.Mockito;
import org.slf4j.LoggerFactory;
import org.springframework.context.support.ResourceBundleMessageSource;
import org.springframework.mock.web.MockHttpServletRequest;
import org.springframework.mock.web.MockMultipartFile;
import org.springframework.test.util.ReflectionTestUtils;
import org.springframework.web.context.request.RequestContextHolder;
import org.springframework.web.context.request.ServletRequestAttributes;
import org.springframework.web.multipart.MultipartFile;

import org.apache.hugegraph.common.Response;
import org.apache.hugegraph.driver.GraphManager;
import org.apache.hugegraph.driver.HugeClient;
import org.apache.hugegraph.entity.graph.EdgeEntity;
import org.apache.hugegraph.entity.schema.EdgeLabelEntity;
import org.apache.hugegraph.entity.schema.VertexLabelEntity;
import org.apache.hugegraph.exception.ExternalException;
import org.apache.hugegraph.exception.InternalException;
import org.apache.hugegraph.exception.ServerCapabilityUnavailableException;
import org.apache.hugegraph.exception.ServerException;
import org.apache.hugegraph.handler.ExceptionAdvisor;
import org.apache.hugegraph.handler.MessageSourceHandler;
import org.apache.hugegraph.service.auth.UserService;
import org.apache.hugegraph.service.graph.GraphService;
import org.apache.hugegraph.service.schema.EdgeLabelService;
import org.apache.hugegraph.service.schema.PropertyKeyService;
import org.apache.hugegraph.service.schema.VertexLabelService;
import org.apache.hugegraph.structure.constant.IdStrategy;
import org.apache.hugegraph.structure.graph.Edge;
import org.apache.hugegraph.structure.graph.Vertex;
import org.apache.hugegraph.testutil.Assert;
import org.apache.hugegraph.util.Bytes;

public class GraphServiceImportTest {

    @Rule
    public TemporaryFolder files = new TemporaryFolder();

    private Path importCopies;

    @Before
    public void setUp() throws IOException {
        this.importCopies = this.files.newFolder("import-copies").toPath();
    }

    @Test
    public void testImportKeepsReadFailureWhenCopyCleanupFails() throws Exception {
        String marker = "test-upload-copy-marker";
        File unreadable = Files.createDirectory(this.importCopies.resolve(marker)).toFile();
        Files.writeString(unreadable.toPath().resolve("sentinel"), "keep");
        IOException expected = (IOException) Assert.assertThrows(IOException.class, () -> {
            FileUtils.readFileToString(unreadable, StandardCharsets.UTF_8);
        });
        GraphService service = new GraphService();
        UserService userService = Mockito.mock(UserService.class);
        Mockito.when(userService.multipartFileToFile(Mockito.any())).thenReturn(unreadable);
        this.setField(service, "userService", userService);
        HugeClient client = Mockito.mock(HugeClient.class);

        Logger logger = (Logger) LoggerFactory.getLogger(GraphService.class);
        ListAppender<ILoggingEvent> warnings = new ListAppender<>();
        warnings.start();
        logger.addAppender(warnings);
        try {
            IOException actual = (IOException) Assert.assertThrows(IOException.class, () -> {
                service.importJson(client, this.file("{}"));
            });
            Assert.assertEquals(expected.getClass(), actual.getClass());
            Assert.assertEquals(expected.getMessage(), actual.getMessage());
            Mockito.verifyNoInteractions(client);
            Assert.assertEquals("keep", Files.readString(unreadable.toPath().resolve("sentinel")));
            Assert.assertEquals(1, warnings.list.size());
            ILoggingEvent warning = warnings.list.get(0);
            Assert.assertTrue(warning.getFormattedMessage().contains("temporary graph import copy"));
            Assert.assertFalse(warning.getFormattedMessage().contains(marker));
            Assert.assertNull(warning.getThrowableProxy());
        } finally {
            logger.detachAppender(warnings);
            warnings.stop();
        }
    }

    @Test
    public void testImportRejectsPreviewMarkersBeforeAnyGraphInteraction()
           throws Exception {
        String vertex = "{\"id\":\"source\",\"label\":\"person\",\"properties\":{}}";
        String markedVertex = "{\"id\":\"source\",\"label\":\"person\",\"properties\":{}," +
                              "\"~hubble_properties_preview\":true}";
        String markedEdge = "{\"label\":\"knows\",\"source\":\"source\",\"target\":\"source\"," +
                            "\"properties\":{},\"~hubble_properties_preview\":true}";
        String[] inputs = {
                "{\"vertices\":[" + markedVertex + "],\"edges\":[]}",
                "{\"vertices\":[" + vertex + "],\"edges\":[" + markedEdge + "]}",
                "{\"properties_truncated\":true,\"vertices\":[" + vertex + "],\"edges\":[]}"
        };
        for (String json : inputs) {
            GraphService service = this.serviceWithSchemas();
            GraphManager graph = Mockito.mock(GraphManager.class);
            HugeClient client = this.clientWithGraph(graph);
            ExternalException error = (ExternalException) Assert.assertThrows(ExternalException.class, () -> {
                service.importJson(client, this.file(json));
            });
            Assert.assertEquals("graph.import.truncated-preview", error.getMessage());
            Mockito.verifyNoInteractions(graph);
            this.assertNoImportCopies();
        }
    }

    @Test
    public void testImportJsonRejectsOversizedFileBeforeMaterializing()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client = this.clientWithGraph(Mockito.mock(GraphManager.class));
        MultipartFile file = Mockito.mock(MultipartFile.class);
        Mockito.when(file.isEmpty()).thenReturn(false);
        Mockito.when(file.getSize()).thenReturn(Bytes.GB + 1L);

        Assert.assertThrows(ExternalException.class, () -> {
            service.importJson(client, file);
        });

        UserService userService = (UserService) this.getField(service,
                                                             "userService");
        Mockito.verify(userService, Mockito.never())
               .multipartFileToFile(Mockito.any());
    }

    @Test
    public void testImportJsonValidatesEdgesBeforeWritingVertices()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Vertex source = new Vertex("person");
        source.id("source");
        Mockito.when(graph.getVertex("source")).thenReturn(source);
        Mockito.when(graph.getVertex("missing")).thenReturn(null);

        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"source\":\"source\"," +
                      "\"target\":\"missing\",\"properties\":{}}]" +
                      "}";

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("gremlin.edges.linked-vertex.not-exist",
                            e.getMessage());
        Mockito.verify(graph, Mockito.never())
               .addVertex(Mockito.any(Vertex.class));
        Mockito.verify(graph, Mockito.never()).addEdge(Mockito.any());
    }

    @Test
    public void testImportJsonRejectsLabelMismatchBeforeWriting()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Vertex source = new Vertex("person");
        source.id("source");
        Vertex target = new Vertex("software");
        target.id("target");
        Mockito.when(graph.getVertex("target")).thenReturn(target);

        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"source\":\"source\"," +
                      "\"target\":\"target\",\"properties\":{}}]" +
                      "}";

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("graph.edge.link-unmatched-vertex",
                            e.getMessage());
        Mockito.verify(graph, Mockito.never())
               .addVertex(Mockito.any(Vertex.class));
        Mockito.verify(graph, Mockito.never()).addEdge(Mockito.any());
    }

    @Test
    public void testImportJsonReportsMissingSourceAndTargetAsRequired()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client =
                this.clientWithGraph(Mockito.mock(GraphManager.class));
        String json = "{" +
                      "\"vertices\":[]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"target\":\"target\"," +
                      "\"properties\":{}}]" +
                      "}";

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("common.param.cannot-be-null", e.getMessage());
        Assert.assertEquals("source_id", e.args()[0]);
    }

    @Test
    public void testImportJsonReportsMissingTargetAsRequired()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client =
                this.clientWithGraph(Mockito.mock(GraphManager.class));
        String json = "{" +
                      "\"vertices\":[]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"source\":\"source\"," +
                      "\"properties\":{}}]" +
                      "}";

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("common.param.cannot-be-null", e.getMessage());
        Assert.assertEquals("target_id", e.args()[0]);
    }

    @Test
    public void testImportJsonRejectsInvalidJsonAsExternalError()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client =
                this.clientWithGraph(Mockito.mock(GraphManager.class));

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file("{invalid json"));
        });

        Assert.assertEquals("graph.import.invalid-json", e.getMessage());
        this.assertNoImportCopies();
    }

    @Test
    public void testImportJsonRejectsMissingEdgesField()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client =
                this.clientWithGraph(Mockito.mock(GraphManager.class));

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file("{\"vertices\":[]}"));
        });

        Assert.assertEquals("graph.import.missing-field", e.getMessage());
        Assert.assertEquals("edges", e.args()[0]);
    }

    @Test
    public void testImportJsonRejectsMissingVerticesField()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        HugeClient client =
                this.clientWithGraph(Mockito.mock(GraphManager.class));

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file("{\"edges\":[]}"));
        });

        Assert.assertEquals("graph.import.missing-field", e.getMessage());
        Assert.assertEquals("vertices", e.args()[0]);
    }

    @Test
    public void testImportJsonRejectsNonArrayFields()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);

        ExternalException verticesError = (ExternalException)
                                          Assert.assertThrows(ExternalException.class,
                                                              () -> {
            service.importJson(client, this.file("{\"vertices\":{},\"edges\":[]}"));
        });

        Assert.assertEquals("graph.import.field-should-array",
                            verticesError.getMessage());
        Assert.assertEquals("vertices", verticesError.args()[0]);

        ExternalException edgesError = (ExternalException)
                                       Assert.assertThrows(ExternalException.class,
                                                           () -> {
            service.importJson(client, this.file("{\"vertices\":[],\"edges\":{}}"));
        });

        Assert.assertEquals("graph.import.field-should-array",
                            edgesError.getMessage());
        Assert.assertEquals("edges", edgesError.args()[0]);
        Mockito.verify(graph, Mockito.never())
               .addVertex(Mockito.any(Vertex.class));
        Mockito.verify(graph, Mockito.never()).addEdge(Mockito.any());
    }

    @Test
    public void testImportJsonRejectsDuplicateVertexId()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}," +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[]" +
                      "}";

        ExternalException e = (ExternalException)
                              Assert.assertThrows(ExternalException.class,
                                                  () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("graph.import.vertex.duplicate-id",
                            e.getMessage());
        Assert.assertEquals("source", e.args()[0]);
        Mockito.verify(graph, Mockito.never())
               .addVertex(Mockito.any(Vertex.class));
        Mockito.verify(graph, Mockito.never()).addEdge(Mockito.any());
    }

    @Test
    public void testImportJsonAddsValidatedVerticesAndEdges()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenAnswer(invocation -> invocation.getArgument(0));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class)))
               .thenAnswer(invocation -> {
                   Edge edge = invocation.getArgument(0);
                   edge.id("S1:source>target");
                   return edge;
               });
        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}," +
                      "{\"id\":\"target\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"id\":\"edge-1\",\"label\":\"knows\"," +
                      "\"source\":\"source\"," +
                      "\"target\":\"target\",\"properties\":{}}]" +
                      "}";

        Path original = this.files.newFile("caller-graph.json").toPath();
        Files.writeString(original, json);
        MultipartFile upload = new MockMultipartFile("file", "graph.json", "application/json",
                                                    Files.readAllBytes(original)) {
            @Override
            public void transferTo(File destination) throws IOException {
                Files.copy(original, destination.toPath(), StandardCopyOption.REPLACE_EXISTING);
            }
        };
        org.apache.hugegraph.entity.query.GraphView graphView = service.importJson(client, upload);

        Assert.assertEquals(2, graphView.getVertices().size());
        Assert.assertEquals(1, graphView.getEdges().size());
        Mockito.verify(graph, Mockito.never()).getVertex("source");
        Mockito.verify(graph, Mockito.never()).getVertex("target");
        this.assertNoImportCopies();
        Assert.assertEquals(json, Files.readString(original));
    }

    @Test
    public void testImportJsonLinksPrimaryKeyVerticesFromSameFile()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        final int[] vertexIndex = {0};
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenAnswer(invocation -> {
                   Vertex input = invocation.getArgument(0);
                   Vertex created = new Vertex(input.label());
                   created.id(vertexIndex[0]++ == 0 ? "account-source" :
                                                   "account-target");
                   return created;
               });
        Mockito.when(graph.addEdge(Mockito.any(Edge.class)))
               .thenAnswer(invocation -> {
                   Edge edge = invocation.getArgument(0);
                   edge.id("Saccount-source>target");
                   return edge;
               });
        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"account-source\",\"label\":\"account\"," +
                      "\"properties\":{}}," +
                      "{\"id\":\"account-target\",\"label\":\"account\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"id\":\"edge-1\",\"label\":\"follows\"," +
                      "\"source\":\"account-source\"," +
                      "\"target\":\"account-target\",\"properties\":{}}]" +
                      "}";

        org.apache.hugegraph.entity.query.GraphView graphView =
                service.importJson(client, this.file(json));

        Assert.assertEquals(2, graphView.getVertices().size());
        Assert.assertEquals(1, graphView.getEdges().size());
        Mockito.verify(graph, Mockito.never()).getVertex("account-source");
        Mockito.verify(graph, Mockito.never()).getVertex("account-target");
    }

    @Test
    public void testImportJsonDoesNotDeleteVerticesWhenEdgeWriteFails()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenAnswer(invocation -> invocation.getArgument(0));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class)))
               .thenThrow(new RuntimeException("write edge failed"));
        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}," +
                      "{\"id\":\"target\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"source\":\"source\"," +
                      "\"target\":\"target\",\"properties\":{}}]" +
                      "}";

        RuntimeException error = (RuntimeException) Assert.assertThrows(RuntimeException.class, () -> {
            service.importJson(client, this.file(json));
        });

        Mockito.verify(graph, Mockito.never()).deleteVertex(Mockito.any());
        Mockito.verify(graph, Mockito.never()).deleteEdge(Mockito.anyString());
        Assert.assertTrue(error instanceof ExternalException);
        Assert.assertEquals("graph.import.partial-failure", error.getMessage());
        Assert.assertEquals("write edge failed", error.getCause().getMessage());
        Assert.assertEquals(2, ((ExternalException) error).args()[0]);
        Assert.assertEquals(0, ((ExternalException) error).args()[1]);
        this.assertNoImportCopies();
    }

    @Test
    public void testImportJsonDoesNotDeleteEdgesOrVerticesWhenLaterWriteFails()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenAnswer(invocation -> invocation.getArgument(0));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class)))
               .thenAnswer(invocation -> {
                   Edge edge = invocation.getArgument(0);
                   edge.id("S1:source>target");
                   return edge;
               })
               .thenThrow(new RuntimeException("write edge failed"));
        String json = "{" +
                      "\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}," +
                      "{\"id\":\"target\",\"label\":\"person\"," +
                      "\"properties\":{}}]," +
                      "\"edges\":[" +
                      "{\"label\":\"knows\",\"source\":\"source\"," +
                      "\"target\":\"target\",\"properties\":{}}," +
                      "{\"label\":\"knows\",\"source\":\"target\"," +
                      "\"target\":\"source\",\"properties\":{}}]" +
                      "}";

        RuntimeException error = (RuntimeException) Assert.assertThrows(RuntimeException.class, () -> {
            service.importJson(client, this.file(json));
        });

        Mockito.verify(graph, Mockito.never()).deleteEdge(Mockito.anyString());
        Mockito.verify(graph, Mockito.never()).deleteVertex(Mockito.any());
        Assert.assertTrue(error instanceof ExternalException);
        Assert.assertEquals("graph.import.partial-failure", error.getMessage());
        Assert.assertEquals(2, ((ExternalException) error).args()[0]);
        Assert.assertEquals(1, ((ExternalException) error).args()[1]);
    }

    @Test
    public void testImportJsonWarnsWhenFirstWriteResponseIsLost() throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenThrow(new RuntimeException("response lost"));
        String json = "{\"vertices\":[{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}],\"edges\":[]}";

        ExternalException error = (ExternalException) Assert.assertThrows(ExternalException.class, () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("graph.import.partial-failure", error.getMessage());
        Assert.assertEquals(0, error.args()[0]);
        Assert.assertEquals(0, error.args()[1]);
        Mockito.verify(graph, Mockito.never()).deleteVertex(Mockito.any());
        Mockito.verify(graph, Mockito.never()).deleteEdge(Mockito.anyString());
    }

    @Test
    public void testImportJsonReportsOnlyAcknowledgedVertices() throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenAnswer(invocation -> invocation.getArgument(0))
               .thenThrow(new RuntimeException("response lost"));
        String json = "{\"vertices\":[" +
                      "{\"id\":\"source\",\"label\":\"person\",\"properties\":{}}," +
                      "{\"id\":\"target\",\"label\":\"person\",\"properties\":{}}],\"edges\":[]}";

        ExternalException error = (ExternalException) Assert.assertThrows(ExternalException.class, () -> {
            service.importJson(client, this.file(json));
        });

        Assert.assertEquals("graph.import.partial-failure", error.getMessage());
        Assert.assertEquals(1, error.args()[0]);
        Assert.assertEquals(0, error.args()[1]);
        Mockito.verify(graph, Mockito.never()).deleteVertex(Mockito.any());
        Mockito.verify(graph, Mockito.never()).deleteEdge(Mockito.anyString());
    }

    @Test
    public void testPartialImportMessageExplainsAcknowledgedCountsAndUncertainty() {
        ResourceBundleMessageSource messages = new ResourceBundleMessageSource();
        messages.setBasename("i18n/messages");
        messages.setDefaultEncoding("UTF-8");
        messages.setFallbackToSystemLocale(false);
        Object[] counts = {2, 1, "Invalid vertex id"};
        String english = messages.getMessage("graph.import.partial-failure", counts, Locale.ENGLISH);
        String chinese = messages.getMessage("graph.import.partial-failure", counts, Locale.SIMPLIFIED_CHINESE);

        Assert.assertTrue(english.contains("Import failed (Invalid vertex id)."));
        Assert.assertTrue(english.contains("2 vertex and 1 edge"));
        Assert.assertTrue(english.contains("failed request may also have succeeded"));
        Assert.assertTrue(chinese.contains("导入失败（Invalid vertex id）。"));
        Assert.assertTrue(chinese.contains("2 次顶点写入和 1 次边写入"));
        Assert.assertTrue(chinese.contains("失败的请求也可能已成功"));
    }

    @Test
    public void testImportJsonRendersSanitizedServerCauseAcrossLocales()
           throws Exception {
        GraphService service = this.serviceWithSchemas();
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        ServerException rejected = new ServerException(
                "Invalid vertex id '1:bad' Cookie: session=cookie-canary\n" +
                "https://10.0.0.8:8080/graphs?token=secret,sub-canary empty token=");
        rejected.status(400);
        Vertex ok = new Vertex("person");
        ok.id("ok");
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class)))
               .thenReturn(ok)
               .thenThrow(rejected);
        String json = "{\"vertices\":[{\"id\":\"ok\",\"label\":\"person\",\"properties\":{}}," +
                      "{\"id\":\"source\",\"label\":\"person\",\"properties\":{}}],\"edges\":[]}";

        ExternalException error = (ExternalException) Assert.assertThrows(ExternalException.class, () -> {
            service.importJson(client, this.file(json));
        });

        String sanitizedCause = error.args()[2].toString();
        Assert.assertTrue(sanitizedCause.contains("Invalid vertex id '1:bad'"));
        Assert.assertFalse(sanitizedCause.contains("10.0.0.8"));
        Assert.assertFalse(sanitizedCause.contains("cookie-canary"));
        Assert.assertFalse(sanitizedCause.contains("sub-canary"));
        Assert.assertFalse(sanitizedCause.contains("\n"));

        ResourceBundleMessageSource bundle = new ResourceBundleMessageSource();
        bundle.setBasename("i18n/messages");
        bundle.setDefaultEncoding("UTF-8");
        bundle.setFallbackToSystemLocale(false);
        for (Locale locale : new Locale[]{Locale.ENGLISH, Locale.SIMPLIFIED_CHINESE}) {
            Response response = renderWithLocale(bundle, locale, error);
            Assert.assertEquals(400, response.getStatus());
            Assert.assertTrue(response.getMessage().contains("Invalid vertex id '1:bad'"));
            Assert.assertFalse(response.getMessage().contains("cookie-canary"));
            Assert.assertFalse(response.getMessage().contains("sub-canary"));
            if (Locale.SIMPLIFIED_CHINESE.equals(locale)) {
                Assert.assertTrue(response.getMessage().contains("导入失败（"));
                Assert.assertTrue(response.getMessage().contains("）。Server 已确认 1 次顶点写入和 0 次边写入"));
            } else {
                Assert.assertTrue(response.getMessage().contains("Import failed ("));
                Assert.assertTrue(response.getMessage().contains("). Server acknowledged 1 vertex and 0 edge"));
            }
        }
    }

    @Test
    public void testImportJsonPreservesParameterizedCauseBoundsAndInternalStatus()
           throws Exception {
        ResourceBundleMessageSource bundle = new ResourceBundleMessageSource();
        bundle.setBasename("i18n/messages");
        bundle.setDefaultEncoding("UTF-8");
        bundle.setFallbackToSystemLocale(false);
        String json = "{\"vertices\":[{\"id\":\"source\",\"label\":\"person\"," +
                      "\"properties\":{}}],\"edges\":[]}";

        GraphService extService = this.serviceWithSchemas();
        GraphManager extGraph = Mockito.mock(GraphManager.class);
        String longVal = "bad\r\n\t" + "x".repeat(600);
        Mockito.when(extGraph.addVertex(Mockito.any(Vertex.class)))
               .thenThrow(new ExternalException("graph.property.convert.failed", "age", longVal));
        ExternalException wrappedExt = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> {
                    extService.importJson(this.clientWithGraph(extGraph), this.file(json));
                });
        Response extResp = renderWithLocale(bundle, Locale.ENGLISH, wrappedExt);
        Assert.assertEquals(400, extResp.getStatus());
        Assert.assertTrue(extResp.getMessage().contains("Failed to convert property bad"));
        Assert.assertFalse(extResp.getMessage().contains("\n"));
        Assert.assertTrue(extResp.getMessage().length() < 750);

        GraphService intService = this.serviceWithSchemas();
        GraphManager intGraph = Mockito.mock(GraphManager.class);
        Mockito.when(intGraph.addVertex(Mockito.any(Vertex.class)))
               .thenThrow(new InternalException("common.param.should-belong-to", "Kind", "X"));
        ExternalException wrappedInt = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> {
                    intService.importJson(this.clientWithGraph(intGraph), this.file(json));
                });
        Response intResp = renderWithLocale(bundle, Locale.ENGLISH, wrappedInt);
        Assert.assertEquals(500, intResp.getStatus());

        GraphService capService = this.serviceWithSchemas();
        GraphManager capGraph = Mockito.mock(GraphManager.class);
        Mockito.when(capGraph.addVertex(Mockito.any(Vertex.class)))
               .thenThrow(new ServerCapabilityUnavailableException("service.unavailable", null, "h", 1));
        ExternalException wrappedCap = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> {
                    capService.importJson(this.clientWithGraph(capGraph), this.file(json));
                });
        Assert.assertEquals(503, renderWithLocale(bundle, Locale.ENGLISH, wrappedCap).getStatus());
    }

    private static Response renderWithLocale(ResourceBundleMessageSource bundle,
                                             Locale locale,
                                             ExternalException error) {
        MockHttpServletRequest req = new MockHttpServletRequest("POST", "/api/v1.3/graphs");
        req.addHeader("Accept-Language", locale.toLanguageTag());
        req.addPreferredLocale(locale);
        RequestContextHolder.setRequestAttributes(new ServletRequestAttributes(req));
        try {
            MessageSourceHandler handler = new MessageSourceHandler();
            ReflectionTestUtils.setField(handler, "messageSource", bundle);
            ReflectionTestUtils.setField(handler, "request", req);
            ExceptionAdvisor advisor = new ExceptionAdvisor();
            ReflectionTestUtils.setField(advisor, "messageSourceHandler", handler);
            return advisor.exceptionHandler(error);
        } finally {
            RequestContextHolder.resetRequestAttributes();
        }
    }

    @Test
    public void testImportJsonPreservesServerAuthorizationStatus() throws Exception {
        for (int status : new int[]{401, 403}) {
            GraphService service = this.serviceWithSchemas();
            GraphManager graph = Mockito.mock(GraphManager.class);
            HugeClient client = this.clientWithGraph(graph);
            ServerException serverError = new ServerException("denied");
            serverError.status(status);
            Mockito.when(graph.addVertex(Mockito.any(Vertex.class))).thenThrow(serverError);
            String json = "{\"vertices\":[{\"id\":\"source\",\"label\":\"person\"," +
                          "\"properties\":{}}],\"edges\":[]}";

            ExternalException error = (ExternalException) Assert.assertThrows(ExternalException.class, () -> {
                service.importJson(client, this.file(json));
            });

            Assert.assertEquals(status, error.status());
            Assert.assertEquals("graph.import.partial-failure", error.getMessage());
            Mockito.verify(graph, Mockito.never()).deleteVertex(Mockito.any());
        }
    }

    @Test
    public void testAutomaticEdgeCreateAndUpdateKeepEndpointTypes() throws Exception {
        long id = 9007199254740993L;
        String textId = Long.toString(id);
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Vertex numeric = this.vertex("person", id);
        Vertex string = this.vertex("external", textId);
        Mockito.when(graph.getVertex(id)).thenReturn(numeric);
        Mockito.when(graph.getVertex(textId)).thenReturn(string);
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));
        Mockito.when(graph.updateEdgeProperty(Mockito.eq("edge"), Mockito.any(Edge.class)))
               .thenAnswer(call -> call.getArgument(1));

        String json = """
                      {"label":"links","source":9007199254740993,"target":"9007199254740993"}
                      """;
        EdgeEntity request = new ObjectMapper().readValue(json, EdgeEntity.class);
        Edge created = service.addEdge(client, request).getEdges().iterator().next();
        request.setId("edge");
        Edge updated = service.updateEdge(client, "edge", request);
        ObjectMapper mapper = new ObjectMapper().registerModule(
                new SimpleModule().addSerializer(Edge.class, new JacksonConfig.EdgeSerializer()));
        JsonNode serialized = mapper.valueToTree(created);
        Assert.assertEquals("NUMBER", serialized.path("source_type").asText());
        Assert.assertFalse(serialized.has("target_type"));
        Assert.assertEquals(textId, mapper.treeToValue(serialized, EdgeEntity.class).getSourceId());
        for (Edge edge : new Edge[]{created, updated}) {
            Assert.assertEquals(id, edge.sourceId());
            Assert.assertEquals(textId, edge.targetId());
        }
    }

    @Test
    public void testImportAutomaticEdgesResolveNewAliasesAndExistingVertices() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class))).thenAnswer(call -> {
            Vertex vertex = call.getArgument(0);
            Assert.assertNull(vertex.id());
            return this.vertex("person", 99L);
        });
        Mockito.when(graph.getVertex("9")).thenReturn(this.vertex("external", "9"));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> {
            Edge edge = call.getArgument(0);
            edge.id("edge");
            return edge;
        });

        String json = """
                      {"vertices":[{"id":"09","id_type":"NUMBER","label":"person","properties":{}}],
                       "edges":[{"label":"links","source":"09","target":"9","properties":{}}]}
                      """;
        Edge added = service.importJson(client, this.file(json)).getEdges().iterator().next();
        Assert.assertEquals(99L, added.sourceId());
        Assert.assertEquals("9", added.targetId());
        Mockito.verify(graph, Mockito.never()).getVertex(9L);
        Mockito.verify(graph, Mockito.never()).getVertex("09");
    }

    @Test
    public void testLegacyMixedNumericAndStringAliasesAreDistinct() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class))).thenAnswer(call -> {
            Vertex input = call.getArgument(0);
            return input.id() == null ? this.vertex("person", 99L) : input;
        });
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));

        String json = """
                      {"vertices":[{"id":9,"label":"person","properties":{}},
                                   {"id":"9","label":"external","properties":{}}],
                       "edges":[{"label":"links","source":9,"target":"9","properties":{}}]}
                      """;
        Edge added = service.importJson(client, this.file(json)).getEdges().iterator().next();
        Assert.assertEquals(99L, added.sourceId());
        Assert.assertEquals("9", added.targetId());
        Mockito.verify(graph, Mockito.never()).getVertex(Mockito.any());
    }

    @Test
    public void testImportKeepsPreflightEndpointWhenGeneratedIdCollidesWithAlias() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class))).thenReturn(
                this.vertex("person", 99L), this.vertex("person", 9L));
        Mockito.when(graph.getVertex("external")).thenReturn(this.vertex("external", "external"));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));

        String json = """
                      {"vertices":[{"id":"9","label":"person","properties":{}},
                                   {"label":"person","properties":{}}],
                       "edges":[{"label":"links","source":"9","target":"external","properties":{}}]}
                      """;
        Edge added = service.importJson(client, this.file(json)).getEdges().iterator().next();
        Assert.assertEquals(99L, added.sourceId());
        Mockito.verify(graph).getVertex("external");
    }

    @Test
    public void testCreateEdgeWithStringAutomaticIdAndMissingNumericId() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.getVertex("9")).thenReturn(this.vertex("person", "9"));
        Mockito.when(graph.getVertex("external")).thenReturn(this.vertex("external", "external"));
        ServerException missing = new ServerException("missing");
        missing.status(404);
        Mockito.when(graph.getVertex(9L)).thenThrow(missing);
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));

        EdgeEntity request = EdgeEntity.builder().label("links").sourceId("9").targetId("external").build();
        Edge edge = service.addEdge(client, request).getEdges().iterator().next();
        Assert.assertEquals("9", edge.sourceId());

        Mockito.doReturn(this.vertex("person", 9L)).when(graph).getVertex(9L);
        ExternalException ambiguous = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> service.addEdge(client, request));
        Assert.assertEquals("graph.edge.ambiguous-automatic-id", ambiguous.getMessage());

        ServerException denied = new ServerException("denied");
        denied.status(403);
        Mockito.when(graph.getVertex(9L)).thenThrow(denied);
        ServerException error = (ServerException) Assert.assertThrows(
                ServerException.class, () -> service.addEdge(client, request));
        Assert.assertEquals(403, error.status());
        Mockito.verify(graph).addEdge(Mockito.any(Edge.class));
    }

    @Test
    public void testImportPaddedStoredEndpointDoesNotMatchUnpaddedFileAlias() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.getVertex("09")).thenReturn(this.vertex("person", "09"));
        Mockito.when(graph.getVertex("external")).thenReturn(this.vertex("external", "external"));
        Mockito.when(graph.addVertex(Mockito.any(Vertex.class))).thenReturn(this.vertex("person", 99L));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));

        String json = """
                      {"vertices":[{"id":"9","id_type":"NUMBER","label":"person","properties":{}}],
                       "edges":[{"label":"links","source":"09","target":"external","properties":{}}]}
                      """;
        Edge added = service.importJson(client, this.file(json)).getEdges().iterator().next();
        Assert.assertEquals("09", added.sourceId());
        Mockito.verify(graph, Mockito.never()).getVertex(9L);
    }

    @Test
    public void testCreateEdgeKeepsExistingPaddedAutomaticIdAsText() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        Mockito.when(graph.getVertex("09")).thenReturn(this.vertex("person", "09"));
        Mockito.when(graph.getVertex(9L)).thenReturn(this.vertex("person", 9L));
        Mockito.when(graph.getVertex("external")).thenReturn(this.vertex("external", "external"));
        Mockito.when(graph.addEdge(Mockito.any(Edge.class))).thenAnswer(call -> call.getArgument(0));

        EdgeEntity request = EdgeEntity.builder().label("links").sourceId("09").targetId("external").build();
        Edge edge = service.addEdge(client, request).getEdges().iterator().next();
        Assert.assertEquals("09", edge.sourceId());
        Mockito.verify(graph, Mockito.never()).getVertex(9L);
    }

    @Test
    public void testImportRejectsAmbiguousAutomaticAliasBeforeWriting() throws Exception {
        GraphService service = this.serviceWithSchemas(IdStrategy.AUTOMATIC);
        GraphManager graph = Mockito.mock(GraphManager.class);
        HugeClient client = this.clientWithGraph(graph);
        String json = """
                      {"vertices":[{"id":"9","id_type":"NUMBER","label":"person","properties":{}},
                                   {"id":"9","label":"person","properties":{}}],
                       "edges":[{"label":"links","source":"9","target":"9","properties":{}}]}
                      """;
        ExternalException error = (ExternalException) Assert.assertThrows(
                ExternalException.class, () -> service.importJson(client, this.file(json)));
        Assert.assertEquals("graph.edge.ambiguous-automatic-id", error.getMessage());
        Mockito.verifyNoInteractions(graph);
    }

    private Vertex vertex(String label, Object id) {
        Vertex vertex = new Vertex(label);
        vertex.id(id);
        return vertex;
    }

    private GraphService serviceWithSchemas() throws Exception {
        return this.serviceWithSchemas(IdStrategy.CUSTOMIZE_STRING);
    }

    private GraphService serviceWithSchemas(IdStrategy strategy) throws Exception {
        GraphService service = new GraphService();

        UserService userService = Mockito.mock(UserService.class);
        Mockito.when(userService.multipartFileToFile(Mockito.any()))
               .thenAnswer(invocation -> {
                   MultipartFile file = invocation.getArgument(0);
                   File temp = Files.createTempFile(this.importCopies, "hubble-import", ".json").toFile();
                   file.transferTo(temp);
                   return temp;
               });
        this.setField(service, "userService", userService);

        VertexLabelService vlService = Mockito.mock(VertexLabelService.class);
        Mockito.when(vlService.get(Mockito.eq("person"), Mockito.any()))
               .thenReturn(VertexLabelEntity.builder()
                                            .name("person")
                                            .idStrategy(strategy)
                                            .properties(Collections.emptySet())
                                            .build());
        Mockito.when(vlService.get(Mockito.eq("account"), Mockito.any()))
               .thenReturn(VertexLabelEntity.builder()
                                            .name("account")
                                            .idStrategy(IdStrategy.PRIMARY_KEY)
                                            .properties(Collections.emptySet())
                                            .build());
        Mockito.when(vlService.get(Mockito.eq("external"), Mockito.any()))
               .thenReturn(VertexLabelEntity.builder()
                                            .name("external")
                                            .idStrategy(IdStrategy.CUSTOMIZE_STRING)
                                            .properties(Collections.emptySet())
                                            .build());
        this.setField(service, "vlService", vlService);

        EdgeLabelService elService = Mockito.mock(EdgeLabelService.class);
        Mockito.when(elService.get(Mockito.eq("knows"), Mockito.any()))
               .thenReturn(EdgeLabelEntity.builder()
                                          .name("knows")
                                          .sourceLabel("person")
                                          .targetLabel("person")
                                          .properties(Collections.emptySet())
                                          .build());
        Mockito.when(elService.get(Mockito.eq("follows"), Mockito.any()))
               .thenReturn(EdgeLabelEntity.builder()
                                          .name("follows")
                                          .sourceLabel("account")
                                          .targetLabel("account")
                                          .properties(Collections.emptySet())
                                          .build());
        Mockito.when(elService.get(Mockito.eq("links"), Mockito.any()))
               .thenReturn(EdgeLabelEntity.builder()
                                          .name("links")
                                          .sourceLabel("person")
                                          .targetLabel("external")
                                          .properties(Collections.emptySet())
                                          .build());
        this.setField(service, "elService", elService);

        this.setField(service, "pkService",
                      Mockito.mock(PropertyKeyService.class));
        return service;
    }

    private HugeClient clientWithGraph(GraphManager graph) {
        HugeClient client = Mockito.mock(HugeClient.class);
        Mockito.when(client.graph()).thenReturn(graph);
        return client;
    }

    private MultipartFile file(String content) {
        return new MockMultipartFile("file", "graph.json",
                                     "application/json",
                                     content.getBytes(StandardCharsets.UTF_8));
    }

    private void assertNoImportCopies() throws IOException {
        try (Stream<Path> copies = Files.list(this.importCopies)) {
            Assert.assertEquals(0L, copies.count());
        }
    }

    private void setField(Object object, String name, Object value)
                          throws Exception {
        Field field = object.getClass().getDeclaredField(name);
        field.setAccessible(true);
        field.set(object, value);
    }

    private Object getField(Object object, String name) throws Exception {
        Field field = object.getClass().getDeclaredField(name);
        field.setAccessible(true);
        return field.get(object);
    }
}
