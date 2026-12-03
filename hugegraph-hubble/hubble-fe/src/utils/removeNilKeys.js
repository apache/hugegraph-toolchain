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
    return cleanValue(obj, true);
}

function cleanValue(obj, decodeNumbers) {
    if (_.isString(obj)) {
        return sanitizeString(obj, decodeNumbers);
    }
    if (_.isArray(obj)) {
        return sanitizeArray(obj, decodeNumbers);
    }
    if (_.isPlainObject(obj)) {
        return sanitizeObject(obj, decodeNumbers);
    }
    return obj;
}

function isProvided(value) {
    const typeIsNotSupported = !_.isNil(value) && !_.isString(value)
    && !_.isArray(value) && !_.isPlainObject(value);
    return typeIsNotSupported || !_.isEmpty(value);
}

function decodeNumericMarker(value) {
    const marker = /^(\\*)`([^`\r\n]+)`$/u.exec(value);
    if (marker?.[0] !== value || !marker[2].trim()) {
        return value;
    }

    const number = Number(marker[2]);
    const underflowed = number === 0 && /[1-9]/u.test(marker[2].split(/[eE]/u)[0]);
    if (underflowed || !Number.isFinite(number) || (Number.isInteger(number) && !Number.isSafeInteger(number))) {
        return value;
    }
    // One leading backslash keeps a numeric marker as a string ID.
    return marker[1] ? value.slice(1) : number;
}

function sanitizeString(str, decodeNumbers) {
    if (!str) return null;
    return decodeNumbers ? decodeNumericMarker(str) : str;
}

function sanitizeArray(arr, decodeNumbers) {
    return _.filter(_.map(arr, value => cleanValue(value, decodeNumbers)), isProvided);
}

function sanitizeObject(obj, decodeNumbers) {
    // Properties have already been parsed according to the form's value syntax.
    return _.pickBy(_.mapValues(obj, (value, key) => cleanValue(value, decodeNumbers && key !== 'properties')), isProvided);
}

