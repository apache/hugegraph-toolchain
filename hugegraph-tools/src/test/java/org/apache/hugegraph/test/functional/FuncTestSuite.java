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

package org.apache.hugegraph.test.functional;

import org.apache.hugegraph.manager.BackupShardJournalTest;
import org.junit.runner.RunWith;
import org.junit.runners.Suite;

@RunWith(Suite.class)
@Suite.SuiteClasses({
    AuthBackupTest.class,
    AuthRestoreTest.class,
    AuthRestoreSafetyTest.class,
    CommandTest.class,
    BackupRestoreTest.class,
    BackupRestoreSafetyTest.class,
    RetryManagerTest.class,
    RestoreFailureTest.class,
    RestoreOrderTest.class,
    MigrateRecoveryTest.class,
    HdfsDirectoryTest.class,
    LocalDirectoryTest.class,
    BackupFailureTest.class,
    BackupShardDiagnosticsTest.class,
    BackupShardJournalTest.class,
    DumpGraphManagerTest.class,
    JsonGraphTest.class,
    DumpGraphWorkerTest.class,
    ToolsCheckTest.class
})
public class FuncTestSuite {
}
