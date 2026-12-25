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

export function syncRelatedProperties(form, existing, isEdit, keyField) {
    const propertyField = isEdit ? 'append_properties' : 'properties';
    const indexField = isEdit ? 'append_property_indexes' : 'property_indexes';
    const choices = new Map();
    for (const property of [...existing, ...(form.getFieldValue(propertyField) ?? [])]) {
        if (property?.name && !choices.has(property.name)) {
            choices.set(property.name, {...property, label: property.name, value: property.name});
        }
    }

    const prune = (path, isAvailable) => {
        const current = form.getFieldValue(path);
        if (Array.isArray(current)) {
            const next = current.filter(isAvailable);
            if (next.length !== current.length) {
                form.setFieldValue(path, next);
            }
        }
    };
    const isAvailable = name => choices.has(name);
    const isNonNullable = name => isAvailable(name) && !choices.get(name).nullable;
    if (!isEdit) {
        prune(keyField, isNonNullable);
    }
    // The create API rejects nullable display fields. An edit sends the full saved style as userdata.
    const isDisplayProperty = isEdit ? isAvailable : isNonNullable;
    prune(['style', 'display_fields'], name => name === '~id' || isDisplayProperty(name));
    (form.getFieldValue(indexField) ?? []).forEach((_, index) => {
        prune([indexField, index, 'fields'], isAvailable);
    });

    form.validateFields([propertyField]).catch(() => {});
    return Array.from(choices.values());
}
