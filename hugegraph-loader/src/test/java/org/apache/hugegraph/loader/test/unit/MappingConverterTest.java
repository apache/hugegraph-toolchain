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

package org.apache.hugegraph.loader.test.unit;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;

import org.apache.hugegraph.loader.MappingConverter;
import org.apache.hugegraph.loader.exception.LoadException;
import org.apache.hugegraph.testutil.Assert;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

public class MappingConverterTest {

    @Rule
    public TemporaryFolder temporary = new TemporaryFolder();

    @Test
    public void testConvertV1ToV2() throws IOException {
        String v1Json = "{" +
                        "  \"vertices\": [" +
                        "    {" +
                        "      \"label\": \"user\"," +
                        "      \"input\": {" +
                        "        \"type\": \"file\"," +
                        "        \"path\": \"users.dat\"," +
                        "        \"format\": \"TEXT\"," +
                        "        \"delimiter\": \"::\"," +
                        "        \"header\": [\"UserID\", \"Gender\", \"Age\", " +
                        "\"Occupation\", \"Zip-code\"]" +
                        "      }," +
                        "      \"ignored\": [\"Gender\", \"Age\", \"Occupation\", " +
                        "\"Zip-code\"]," +
                        "      \"field_mapping\": {" +
                        "        \"UserID\": \"id\"" +
                        "      }" +
                        "    }" +
                        "  ]," +
                        "  \"edges\": [" +
                        "    {" +
                        "      \"label\": \"rating\"," +
                        "      \"source\": [\"UserID\"]," +
                        "      \"target\": [\"MovieID\"]," +
                        "      \"input\": {" +
                        "        \"type\": \"file\"," +
                        "        \"path\": \"ratings.dat\"," +
                        "        \"format\": \"TEXT\"," +
                        "        \"delimiter\": \"::\"," +
                        "        \"header\": [\"UserID\", \"MovieID\", \"Rating\", " +
                        "\"Timestamp\"]" +
                        "      }," +
                        "      \"ignored\": [\"Timestamp\"]," +
                        "      \"field_mapping\": {" +
                        "        \"UserID\": \"id\"," +
                        "        \"MovieID\": \"id\"," +
                        "        \"Rating\": \"rate\"" +
                        "      }" +
                        "    }" +
                        "  ]" +
                        "}";
        Path input = this.writeInput(v1Json);
        MappingConverter.main(new String[]{input.toString()});

        String actualV2Json = Files.readString(input.resolveSibling("struct-v2.json"));
        String expectV2Json = "{\"version\":\"2.0\"," +
                              "\"structs\":[{\"id\":\"1\",\"skip\":false," +
                              "\"input\":{\"type\":\"FILE\",\"path\":\"users.dat\"," +
                              "\"file_filter\":{\"extensions\":[\"*\"]}," +
                              "\"dir_filter\":{\"include_regex\":\"\",\"exclude_regex\":\"\"}," +
                              "\"format\":\"TEXT\",\"delimiter\":\"::\"," +
                              "\"date_format\":\"yyyy-MM-dd HH:mm:ss\"," +
                              "\"extra_date_formats\":[]," +
                              "\"time_zone\":\"GMT+8\",\"skipped_line\":{\"regex\":\"" +
                              "(^#|^//).*|\"},\"compression\":\"NONE\"," +
                              "\"batch_size\":500,\"header\":[\"UserID\",\"Gender\"," +
                              "\"Age\",\"Occupation\",\"Zip-code\"]," +
                              "\"charset\":\"UTF-8\",\"list_format\":null,\"split_count\":0}," +
                              "\"vertices\":[{\"label\":\"user\",\"skip\":false," +
                              "\"id\":null,\"unfold\":false," +
                              "\"field_mapping\":{\"UserID\":\"id\"}," +
                              "\"value_mapping\":{},\"selected\":[]," +
                              "\"ignored\":[\"Occupation\",\"Zip-code\",\"Gender\"," +
                              "\"Age\"],\"null_values\":[\"\"]," +
                              "\"update_strategies\":{}}],\"edges\":[]},{\"id\":\"2\"," +
                              "\"skip\":false,\"input\":{\"type\":\"FILE\"," +
                              "\"path\":\"ratings.dat\"," +
                              "\"file_filter\":{\"extensions\":[\"*\"]}," +
                              "\"dir_filter\":{\"include_regex\":\"\",\"exclude_regex\":\"\"}," +
                              "\"format\":\"TEXT\",\"delimiter\":\"::\"," +
                              "\"date_format\":\"yyyy-MM-dd HH:mm:ss\"," +
                              "\"extra_date_formats\":[]," +
                              "\"time_zone\":\"GMT+8\",\"skipped_line\":{\"regex\":\"" +
                              "(^#|^//).*|\"},\"compression\":\"NONE\"," +
                              "\"batch_size\":500,\"header\":[\"UserID\",\"MovieID\"," +
                              "\"Rating\",\"Timestamp\"],\"charset\":\"UTF-8\"," +
                              "\"list_format\":null,\"split_count\":0},\"vertices\":[]," +
                              "\"edges\":[{\"label\":\"rating\",\"skip\":false," +
                              "\"source\":[\"UserID\"],\"unfold_source\":false," +
                              "\"target\":[\"MovieID\"],\"unfold_target\":false," +
                              "\"field_mapping\":{\"UserID\":\"id\",\"MovieID\":\"id\"," +
                              "\"Rating\":\"rate\"},\"value_mapping\":{},\"selected\":[]," +
                              "\"ignored\":[\"Timestamp\"],\"null_values\":[\"\"]," +
                              "\"update_strategies\":{}}]}]}";
        Assert.assertEquals(expectV2Json, actualV2Json);
    }

    @Test
    public void testInvalidMappingDoesNotCreateOutput() throws IOException {
        Path input = this.writeInput("{\"version\":\"2.0\",\"structs\":[]}");
        Assert.assertThrows(LoadException.class, () ->
                MappingConverter.main(new String[]{input.toString()}));
        Assert.assertFalse(Files.exists(input.resolveSibling("struct-v2.json")));
    }

    private Path writeInput(String contents) throws IOException {
        Path input = this.temporary.newFile("struct.json").toPath();
        return Files.writeString(input, contents);
    }
}
