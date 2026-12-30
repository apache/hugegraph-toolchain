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

const MIN_SIGNED_LONG = -9223372036854775808n;
const MAX_SIGNED_LONG = 9223372036854775807n;

export default function removeNilKeys(obj) {
    return cleanValue(obj, true);
}

export function trimIdSeparators(id) {
    let start = 0;
    let end = id.length;
    while (start < end && (id[start] === ' ' || id[start] === '\t')) start++;
    while (end > start && (id[end - 1] === ' ' || id[end - 1] === '\t')) end--;
    return id.slice(start, end);
}

export function splitVertexIds(value) {
    return value.split(',').map(id => {
        // Only complete markers can consume horizontal separator whitespace.
        const token = trimIdSeparators(id);
        return decodeNumericMarker(token) === token ? id : token;
    });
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
    const literal = marker?.[2].trim();
    if (marker?.[0] !== value || !literal) {
        return value;
    }

    const number = Number(literal);
    // An escaped marker is an ID string, independent of numeric precision.
    if (marker[1]) {
        return Number.isNaN(number) || /^[+-]?Infinity$/u.test(literal) ? value : value.slice(1);
    }
    const underflowed = number === 0 && /[1-9]/u.test(literal.split(/[eE]/u)[0]);
    if (underflowed || !Number.isFinite(number)) {
        return value;
    }
    if (Number.isInteger(number) && !Number.isSafeInteger(number)) {
        if (!/^[+-]?\d+$/u.test(literal)) {
            return value;
        }
        const exact = BigInt(literal);
        return exact >= MIN_SIGNED_LONG && exact <= MAX_SIGNED_LONG ? exact : value;
    }
    return number;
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
