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
import i18n from '../../../../i18n';
import removeNilKeys, {splitVertexIds, trimIdSeparators} from '../../../../utils/removeNilKeys';

const validationMessage = key => i18n.t(`analysis.algorithm.validation.${key}`);

export const maxDegreeValidator = (rule, value) => {
    if (_.isNumber(value)) {
        if (value <= 0 && value !== -1) {
            return Promise.reject(new Error(validationMessage('range_or_minus_one')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

export const maxDepthValidator = (rule, value) => {
    if (!_.isNull(value) && !_.isUndefined(value)) {
        if (value <= 0 || value > 5000) {
            return Promise.reject(new Error(validationMessage('max_depth_range')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

export const maxDegreeValidatorForCrossPoint = (rule, value) => {
    if (!_.isNull(value)) {
        if (value <= 0 || value >= 800000) {
            return Promise.reject(new Error(validationMessage('max_limit_range')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('max_limit_range')));
        }
    }
    return Promise.resolve();
};

const readEndpointIds = (typed, legacy) => {
    if (typed == null) return legacy;
    if (!Array.isArray(typed)) throw new Error('Invalid path endpoints');
    return typed.map(entry => {
        if (typeof entry?.id !== 'string' || typeof entry.numeric !== 'boolean'
            || (entry.numeric && !/^-?\d+$/.test(entry.id))) {
            throw new Error('Invalid path endpoint ID');
        }
        return entry.numeric ? BigInt(entry.id) : entry.id;
    });
};

export const readPathResult = data => {
    const {graph_view: graphView, pathnum, path_endpoints: endpoints} = data ?? {};
    const endpointIds = [endpoints?.sources, endpoints?.targets];
    const collections = [graphView?.vertices, graphView?.edges, ...endpointIds];
    if ([graphView, endpoints].some(value => value != null && (typeof value !== 'object' || Array.isArray(value)))
        || collections.some(value => value != null && !Array.isArray(value))
        || endpointIds.some(ids => ids?.some(id => typeof id !== 'string'))) {
        throw new Error('Invalid path graph or endpoint collections');
    }
    return {graphView, pathnum, endpoints: endpoints && {
        sources: readEndpointIds(endpoints.typed_sources, endpoints.sources),
        targets: readEndpointIds(endpoints.typed_targets, endpoints.targets),
    }};
};

const splitProperty = line => {
    const separator = line.indexOf('=');
    return separator < 0 ? [] : [line.slice(0, separator), line.slice(separator + 1)];
};

export const propertiesValidator = (rule, value) => {
    if (!value) {
        return Promise.resolve();
    }
    const propertiesArr = value.trim().split('\n') || [];
    for (const item of propertiesArr) {
        const [key, value] = splitProperty(item);
        if (!key || !value) {
            return Promise.reject(new Error(validationMessage('properties_format')));
        }
        const valueLength = value.length;
        if (!(valueLength > 2 && value[0] === '\'' && value[valueLength - 1] === '\'')
            && isNaN(+value)
        ) {
            return Promise.reject(new Error(validationMessage('string_value_quote')));
        }
    }
    return Promise.resolve();
};

export const integerValidator = (rule, value) => {
    if (!_.isNull(value) && !_.isUndefined(value)) {
        if (value < 0) {
            return Promise.reject(new Error(validationMessage('non_negative_integer')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

export const positiveIntegerValidator = (rule, value) => {
    if (!_.isNull(value) && !_.isUndefined(value)) {
        if (value <= 0) {
            return Promise.reject(new Error(validationMessage('positive_integer')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};


export const skipDegreeValidator = (_, value) => {
    if (value !== null) {
        if (value < 0 || value > 10000000) {
            return Promise.reject(new Error(validationMessage('skip_degree_range')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

export const includeZeroNumberValidator = (rule, value) => {
    if (!_.isNull(value)) {
        if (value < 0) {
            return Promise.reject(new Error(validationMessage('non_negative_integer')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

export const alphaValidator =  (rule, value) => {
    if (!_.isNull(value)) {
        if (value <= 0 || value > 1) {
            return Promise.reject(new Error(validationMessage('alpha_range')));
        }
    }
    return Promise.resolve();
};


export const topValidator = (_, value) => {
    if (value !== null) {
        if (value <= 0 || value >= 1000) {
            return Promise.reject(new Error(validationMessage('top_range')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('top_range')));
        }
    }
    return Promise.resolve();
};


export const maxDiffValidator = (rule, value) => {
    if (_.isNumber(value) && (value <= 0 || value >= 1)) {
        return Promise.reject(new Error(validationMessage('open_unit_range')));
    }
    return Promise.resolve();
};

export const maxDepthForRankValidator = (rule, value) => {
    if (value !== null) {
        if (value < 2 || value > 50) {
            return Promise.reject(new Error(validationMessage('depth_2_50')));
        }
        if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('depth_2_50')));
        }
    }
    return Promise.resolve();
};

export const greaterThanZeroAndLowerThanOneValidator = (rule, value) => {
    if (value !== null) {
        if (value <= 0 || value >= 1) {
            return Promise.reject(new Error(validationMessage('open_unit_value')));
        }
    }
    return Promise.resolve();
};

export const greaterThanZeroAndLowerThanOneContainsValidator = (rule, value) => {
    if (value !== null) {
        if (value < 0 || value > 1) {
            return Promise.reject(new Error(validationMessage('closed_unit_value')));
        }
    }
    return Promise.resolve();
};


export const greaterThanZeroAndLowerThanTwoThousandAndOneIntegerValidator = (rule, value) => {
    if (value !== null) {
        if (value > 2000 || value < 1 || value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer_1_2000')));
        }
    }
    return Promise.resolve();
};

export const greaterThanOneAndLowerThanOneHundredThousandIntegerValidator = (rule, value) => {
    if (value !== null) {
        if (value > 100000 || value < 1 || value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('value_1_100000')));
        }
    }
    return Promise.resolve();
};

export const greaterThanZeroAndLowerThanOneHundredThousandIntegerValidator = (rule, value) => {
    if (value !== null) {
        if (value > 100000 || value < 0 || value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer_0_100000')));
        }
    }
    return Promise.resolve();
};

export const greaterThanOneAndLowerThanTenThousandIntegerValidator = (rule, value) => {
    if (value !== null) {
        if (value > 100000 || value < 1 && value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer_1_10000')));
        }
    }
    return Promise.resolve();
};

export const limitValidator = (rule, value) => {
    if (value !== null) {
        if (value <= 0 && value !== -1) {
            return Promise.reject(new Error(validationMessage('range_or_minus_one')));
        }
        else if (value % 1 !== 0) {
            return Promise.reject(new Error(validationMessage('integer')));
        }
    }
    return Promise.resolve();
};

// 用于转化Properties格式, 由字符串key1=value1 \n key2=value2 转换为{key1: value1, key2: value2}格式;
export const formatPropertiesValue = properties => {
    const propertiesArr = properties?.trim().split('\n') || [];
    const propertiesValue = {};
    for (const item of propertiesArr) {
        const [key, value] = splitProperty(item);
        if (key && value) {
            const valueLength = value.length;
            if (valueLength > 2 && value[0] === '\'' && value[valueLength - 1] === '\'') {
                propertiesValue[key] = value.slice(1, valueLength - 1);
            }
            else if (!isNaN(+value)) {
                propertiesValue[key] = +value;
            }
        }
    }
    return propertiesValue;
};

const parseEdgeLabels = (value, asJson) => {
    if (!value?.trim()) {
        return [];
    }
    if (!asJson) {
        return value.split(',').filter(name => name.length > 0);
    }
    const names = JSON.parse(value);
    if (!Array.isArray(names) || names.some(name => typeof name !== 'string' || !name.length)) {
        throw new Error('Expected an array of nonempty edge labels');
    }
    return names;
};

export const edgeStepLabelsRule = modeField => ({getFieldValue}) => ({
    validator(_, value) {
        try {
            parseEdgeLabels(value, getFieldValue(modeField));
            return Promise.resolve();
        }
        catch {
            return Promise.reject(new Error(validationMessage('edge_step_labels')));
        }
    },
});

const edgeStepDegree = value => typeof value === 'string' ? (value.trim() ? Number(value) : undefined) : value;

export const edgeStepDegreeValidator = (rule, value) => maxDegreeValidator(rule, edgeStepDegree(value));

const formatEdgeStep = ({label, labels = label, labels_as_json, max_degree, properties, weight_by, ...step}) => {
    const payload = removeNilKeys({...step, degree: edgeStepDegree(max_degree)});
    const parsedProperties = formatPropertiesValue(properties);
    if (!_.isEmpty(parsedProperties)) {
        payload.properties = parsedProperties;
    }
    if (weight_by) {
        payload.weight_by = weight_by;
    }
    const names = parseEdgeLabels(labels, labels_as_json);
    if (names.length) {
        // Edge labels are strings, even if they look like numeric vertex IDs.
        payload.labels = names;
    }
    return payload;
};

const formatEdgeSteps = steps => steps.map(item => formatEdgeStep(item ?? {}));

export const formatEdgeStepRequest = ({step, steps, path_patterns, ...values}) => {
    const payload = removeNilKeys(values);
    if (step) {
        payload.step = formatEdgeStep(step);
    }
    if (steps?.length) {
        payload.steps = formatEdgeSteps(steps);
    }
    if (path_patterns?.length) {
        payload.path_patterns = path_patterns.map(({steps}) => ({steps: formatEdgeSteps(steps)}));
    }
    return payload;
};

export const edgeStepSampleRule = degreeField => ({getFieldValue}) => ({
    validator(rule, value) {
        const degree = edgeStepDegree(getFieldValue(degreeField)) ?? 10000;
        if (degree !== -1 && degree < (value ?? 100)) {
            return Promise.reject(new Error(validationMessage('edge_step_sample')));
        }
        return maxDegreeValidator(rule, value);
    },
});

export const edgeStepSkipDegreeRule = (degreeField, defaultSkipDegree = 100000) => ({getFieldValue}) => ({
    validator(rule, value) {
        // Match the Java Client EdgeStep defaults when a form field is omitted.
        const degree = edgeStepDegree(getFieldValue(degreeField)) ?? 10000;
        const skipDegree = value ?? defaultSkipDegree;
        return skipDegreeValidator(rule, skipDegree).then(() => {
            if (skipDegree > 0 && (degree === -1 || skipDegree < degree)) {
                throw new Error(validationMessage('edge_step_skip_degree'));
            }
        });
    },
});

const preserveLongVertexId = id => {
    const integer = /^`\s*([+-]?\d+|0x[\da-f]+|0b[01]+|0o[0-7]+)\s*`$/i.exec(
        trimIdSeparators(id)
    )?.[1];
    return integer !== undefined && !Number.isSafeInteger(Number(integer)) ? BigInt(integer) : id;
};
export const formatVerticesValue = value => {
    const {ids, label, properties} = value;
    const result = {
        ids: ids && splitVertexIds(ids).map(preserveLongVertexId),
        label,
        properties: formatPropertiesValue(properties),
    };
    return result;
};
