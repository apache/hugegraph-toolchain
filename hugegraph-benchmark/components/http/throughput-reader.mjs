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

import { analyze, analyzeStage } from "./analyzer.mjs";
import { reportThroughput, reportEvidenceSource, readGraphInitialization } from "./throughput-report.mjs";
import { json } from "./common.mjs";
import { serveReportFacts } from "./report-facts.mjs";
import { join, resolve } from "node:path";
import { writeComponentResult } from "../../dist/io.js";
const [action, input, out, diagnostics] = process.argv.slice(2);
if (action === "report-facts") {
    let facts;
    await serveReportFacts((step) => {
        if (facts) return facts.respond(step);
        facts = reportEvidenceSource(
            step.directory,
            step.out,
            { targetDiagnostics: step.diagnostics },
            step.input,
        ).facts;
    });
} else if (action === "public-report") {
    await writeComponentResult(() =>
        reportThroughput(resolve(input), resolve(out), {
            targetDiagnostics: diagnostics && resolve(diagnostics),
        }),
    );
} else {
    try {
        let result;
        switch (action) {
            case "analyze":
                result = await analyze(input);
                break;
            case "analyze-stage":
                result = await analyzeStage(input);
                break;
            case "report":
                result = await reportThroughput(input, out);
                break;
            case "initialize":
                result = await readGraphInitialization(input, await json(join(input, "plan.json"), 8388608));
                break;
            default:
                throw new Error("Invalid reader action");
        }
        if (!result) throw new Error("Invalid reader action");
        process.stdout.write(JSON.stringify(result) + "\n");
    } catch (e) {
        process.stderr.write(String(e) + "\n");
        process.exitCode = 1;
    }
}
