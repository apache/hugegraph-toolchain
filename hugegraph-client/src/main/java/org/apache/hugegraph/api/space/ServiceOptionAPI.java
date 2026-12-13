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

package org.apache.hugegraph.api.space;

import org.apache.hugegraph.api.API;
import org.apache.hugegraph.client.RestClient;
import org.apache.hugegraph.rest.RestResult;
import org.apache.hugegraph.structure.constant.HugeType;

import java.util.List;

/**
 * @deprecated This API has no default request path. The constructor leaves
 *             the path unset, so calling {@link #get()} on a directly created
 *             instance fails before sending an HTTP request. Existing
 *             subclasses can still set their own path.
 */
@Deprecated
public class ServiceOptionAPI extends API {

    public ServiceOptionAPI(RestClient client) {
        super(client);
    }

    @Override
    protected String type() {
        return HugeType.SERVICEOPTIONS.string();
    }

    public Object get() {
        RestResult result = this.client.get(this.path());

        return result.readObject(List.class);
    }
}
