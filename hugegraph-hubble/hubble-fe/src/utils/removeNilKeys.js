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
 * distributed under the License is distributed on an "AS IS" BASIS, WITHOUT
 * WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the
 * License for the specific language governing permissions and limitations
 * under the License.
 */

import _ from 'lodash';

export default function removeNilKeys(obj) {
    return sanitize(obj, true);
}

function sanitize(value, convertNumbers) {
    if (_.isString(value)) {
        if (_.isEmpty(value)) return null;
        return convertNumbers ? transToNumber(value) : value;
    }
    if (_.isArray(value)) {
        return _.filter(value.map(item => sanitize(item, convertNumbers)), isProvided);
    }
    if (_.isPlainObject(value)) {
        // Algorithm forms have already assigned types to property filter values.
        return _.pickBy(_.mapValues(value, (item, key) => sanitize(item, convertNumbers && key !== 'properties')),
            isProvided);
    }
    return value;
}

function isProvided(value) {
    const typeIsNotSupported = !_.isNil(value) && !_.isString(value)
    && !_.isArray(value) && !_.isPlainObject(value);
    return typeIsNotSupported || !_.isEmpty(value);
}

function transToNumber(val) {
    const matchVal = val.match(/`(.*)`/);

    return matchVal ? Number(matchVal[1]) : val;
}
