/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { text } from "node:stream/consumers";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { writeComponentResult } from "./io.js";
import { controllerJson } from "./native-task-plan.js";

export async function inspectSpecification(command: "verify" | "questions" | "schema", id?: string): Promise<unknown> {
    return (await controllerJson<{ data?: unknown }>(["__benchmark-spec", command, ...(id ? [id] : [])], {})).data;
}

if (process.argv[2] === "--response-diagnostic" && resolve(process.argv[1]!) === fileURLToPath(import.meta.url)) {
    await writeComponentResult(async () => {
        try {
            // Accessing schemaVersion also preserves the diagnostic for JSON null.
            void JSON.parse(await text(process.stdin)).schemaVersion;
            return { diagnostic: "Unexpected specification component response" };
        } catch (error) {
            return { diagnostic: (error as Error).message };
        }
    });
}
