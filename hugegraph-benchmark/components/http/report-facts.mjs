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

import { createInterface } from "node:readline";

// The owner closes stdin after the final reply. If it disappears during an
// active read, exit immediately so nested evidence readers see EOF as well.
export async function serveReportFacts(respond) {
    const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
    let disconnected = false,
        active = false;
    lines.once("close", () => {
        disconnected = true;
        if (active) process.exit(1);
    });
    for await (const line of lines) {
        if (disconnected) break;
        active = true;
        const reply = await respond(JSON.parse(line));
        active = false;
        if (reply !== undefined)
            await new Promise((resolve, reject) =>
                process.stdout.write(JSON.stringify(reply) + "\n", (err) => (err ? reject(err) : resolve())),
            );
    }
}
