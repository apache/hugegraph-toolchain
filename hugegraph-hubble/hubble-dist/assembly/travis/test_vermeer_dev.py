#!/usr/bin/env python3
# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements. See the NOTICE file distributed with
# this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0
# (the "License"); you may not use this file except in compliance with
# the License. You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Isolated synthetic fixtures only; never start or inspect the retained stack."""

import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

SCRIPT = Path(__file__).with_name('vermeer_dev.py')
SPEC = importlib.util.spec_from_file_location('vermeer_dev_test_subject', SCRIPT)
DEV = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(DEV)
FIXTURE = 'synthetic-fixture-only'


class PrivateDevelopmentFilesTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        # No inherited credential selectors may enter a configure fixture.
        environment = mock.patch.dict(os.environ, {}, clear=True)
        environment.start()
        self.addCleanup(environment.stop)
        self.setup = self.root / 'home'
        self.run = self.setup / 'integration'
        self.source = self.root / 'source'
        self.repo = self.root / 'repo'
        paths = mock.patch.multiple(DEV, SETUP=self.setup, RUN=self.run,
                                    SOURCE=self.source, REPO=self.repo,
                                    GO=self.setup / 'tools/go')
        paths.start()
        self.addCleanup(paths.stop)

    def synthetic_file(self, name='input', mode=0o600, value=FIXTURE):
        path = self.root / name
        path.write_text(value)
        path.chmod(mode)
        return path

    def prepare_configuration_fixture(self):
        (self.source / 'config').mkdir(parents=True)
        for mode in ('master', 'worker'):
            (self.source / f'config/{mode}.ini').write_text('host=0.0.0.0\n')
        template = self.repo / 'hugegraph-hubble/hubble-dist/assembly/static/conf/hugegraph-hubble.properties'
        template.parent.mkdir(parents=True)
        template.write_text('dashboard.address=127.0.0.1:8092\npd.enabled=false\nvermeer.url=\n')

    def retained_process(self, name):
        pidfile = self.run / (f'vermeer/{name}.pid' if name in ('master', 'worker') else f'{name}.pid')
        pidfile.parent.mkdir(parents=True, exist_ok=True)
        pidfile.write_text('12345')
        command = self.root / 'proc/12345/cmdline'
        command.parent.mkdir(parents=True, exist_ok=True)
        return pidfile, command

    def synthetic_process_path(self, value):
        text = str(value)
        if text == '/proc' or text.startswith('/proc/'):
            return self.root / text.lstrip('/')
        return Path(value)

    def test_retained_start_requires_the_full_component_command(self):
        _, command = self.retained_process('master')
        expected = DEV.process_args('master')
        alternatives = [DEV.process_args('worker'),
                        [expected[0], f'--env={self.root}/other-stack/master.ini']]
        with mock.patch.object(DEV, 'Path', side_effect=self.synthetic_process_path), \
                mock.patch.object(DEV.subprocess, 'Popen') as spawn:
            for arguments in alternatives:
                command.write_bytes(b'\0'.join(os.fsencode(str(arg)) for arg in arguments) + b'\0')
                with self.assertRaises(RuntimeError):
                    DEV.process('master', expected, self.run, 6688)
            command.write_bytes(b'\0'.join(os.fsencode(str(arg)) for arg in expected) + b'\0')
            DEV.process('master', expected, self.run, 6688)
            spawn.assert_not_called()

    def test_stop_preserves_other_component_or_stack_processes(self):
        pidfile, command = self.retained_process('master')
        for arguments in (DEV.process_args('worker'),
                          [self.setup / 'vermeer-bin', f'--env={self.root}/other-stack/master.ini']):
            command.write_bytes(b'\0'.join(os.fsencode(str(arg)) for arg in arguments) + b'\0')
            with mock.patch.object(DEV, 'Path', side_effect=self.synthetic_process_path), \
                    mock.patch.object(DEV.os, 'kill') as signal:
                with self.assertRaises(RuntimeError):
                    DEV.stop('vermeer')
                signal.assert_not_called()
                self.assertTrue(pidfile.exists())

    def test_stop_signals_only_the_expected_hubble_command(self):
        pidfile, command = self.retained_process('hubble')
        (self.run / 'hubble-classpath').write_text('synthetic-classpath')
        arguments = DEV.process_args('hubble')
        command.write_bytes(b'\0'.join(os.fsencode(str(arg)) for arg in arguments) + b'\0')
        with mock.patch.object(DEV, 'Path', side_effect=self.synthetic_process_path), \
                mock.patch.object(DEV.os, 'kill', side_effect=lambda *_: command.write_bytes(b'')) as signal:
            DEV.stop('hubble')
            signal.assert_called_once_with(12345, DEV.signal.SIGTERM)
        self.assertFalse(pidfile.exists())

    def test_new_file_and_parent_are_private_with_permissive_umask(self):
        path = self.root / 'new-parent/output'
        previous = os.umask(0o022)
        try:
            DEV.private_file(path, FIXTURE)
        finally:
            os.umask(previous)
        self.assertEqual(0o700, stat.S_IMODE(path.parent.stat().st_mode))
        self.assertEqual(0o600, stat.S_IMODE(path.stat().st_mode))
        self.assertTrue(path.read_text() == FIXTURE)

    def test_existing_file_is_private_before_truncation_and_write(self):
        path = self.synthetic_file(mode=0o644)
        truncate = os.ftruncate
        fdopen = os.fdopen
        modes = []

        def checked_truncate(fd, length):
            modes.append(stat.S_IMODE(os.fstat(fd).st_mode))
            return truncate(fd, length)

        @contextlib.contextmanager
        def checked_writer(fd, *args, **kwargs):
            with fdopen(fd, *args, **kwargs) as output:
                class Writer:
                    def write(self, value):
                        modes.append(stat.S_IMODE(os.fstat(fd).st_mode))
                        return output.write(value)
                yield Writer()

        with mock.patch.object(DEV.os, 'ftruncate', side_effect=checked_truncate), \
                mock.patch.object(DEV.os, 'fdopen', side_effect=checked_writer):
            DEV.private_file(path, FIXTURE)
        self.assertEqual([0o600, 0o600], modes)

    def test_exclusive_creation_never_overwrites_an_existing_file(self):
        path = self.synthetic_file()
        before = path.read_bytes()
        with self.assertRaises(FileExistsError):
            DEV.private_file(path, '', exclusive=True)
        self.assertTrue(path.read_bytes() == before)

    def test_symlink_output_does_not_change_its_target(self):
        target = self.synthetic_file(mode=0o644)
        link = self.root / 'link'
        link.symlink_to(target)
        with self.assertRaises(OSError):
            DEV.private_file(link, '')
        self.assertTrue(target.read_text() == FIXTURE)
        self.assertEqual(0o644, stat.S_IMODE(target.stat().st_mode))

    def test_hard_link_output_is_rejected_before_chmod_or_write(self):
        target = self.synthetic_file(mode=0o644)
        link = self.root / 'hard-link'
        os.link(target, link)
        with self.assertRaises(RuntimeError):
            DEV.private_file(link, '')
        self.assertTrue(target.read_text() == FIXTURE)
        self.assertEqual(0o644, stat.S_IMODE(target.stat().st_mode))

    def test_symlink_parent_is_rejected(self):
        target = self.root / 'directory'
        target.mkdir()
        link = self.root / 'directory-link'
        link.symlink_to(target, target_is_directory=True)
        with self.assertRaises(OSError):
            DEV.private_file(link / 'output', '')
        self.assertFalse(any(target.iterdir()))

    def test_managed_directory_is_private_and_shared_setup_is_not_repermissioned(self):
        directory = self.root / 'directory'
        directory.mkdir(mode=0o755)
        directory.chmod(0o755)
        DEV.owned_directory(directory)
        self.assertEqual(0o755, stat.S_IMODE(directory.stat().st_mode))
        DEV.owned_directory(directory, private=True)
        self.assertEqual(0o700, stat.S_IMODE(directory.stat().st_mode))
        directory.chmod(0o777)
        with self.assertRaises(RuntimeError):
            DEV.private_file(directory / 'output', '')
        self.assertFalse((directory / 'output').exists())

    def test_nonregular_files_are_rejected_without_blocking(self):
        fifo = self.root / 'fifo'
        os.mkfifo(fifo, 0o600)
        code = '''
import importlib.util
from pathlib import Path
import sys
spec = importlib.util.spec_from_file_location('subject', sys.argv[1])
subject = importlib.util.module_from_spec(spec)
spec.loader.exec_module(subject)
for operation in (lambda: subject.private_file(Path(sys.argv[2]), ''),
                  lambda: subject.read_private_secret(Path(sys.argv[2]))):
    try:
        operation()
    except (OSError, RuntimeError):
        continue
    raise SystemExit(2)
'''
        result = subprocess.run([sys.executable, '-c', code, str(SCRIPT), str(fifo)],
                                capture_output=True, timeout=3)
        self.assertEqual(0, result.returncode)
        self.assertEqual(0, len(result.stdout) + len(result.stderr))
        directory = self.root / 'directory'
        directory.mkdir()
        with self.assertRaises(OSError):
            DEV.private_file(directory, '')
        with self.assertRaises(RuntimeError):
            DEV.read_private_secret(self.root)

    def test_external_file_permissions_are_checked_before_read(self):
        path = self.synthetic_file(mode=0o644)
        with mock.patch.object(DEV.os, 'fdopen', side_effect=AssertionError('Unsafe input read')):
            with self.assertRaises(RuntimeError):
                DEV.read_private_secret(path)
        self.assertEqual(0o644, stat.S_IMODE(path.stat().st_mode))

    def test_external_private_read_preserves_permissions(self):
        for mode in (0o400, 0o600):
            with self.subTest(mode=mode):
                path = self.synthetic_file(name=f'input-{mode:o}', mode=mode)
                self.assertTrue(DEV.read_private_secret(path) == FIXTURE)
                self.assertEqual(mode, stat.S_IMODE(path.stat().st_mode))

    def test_external_symlink_and_missing_input_are_rejected(self):
        target = self.synthetic_file()
        link = self.root / 'link'
        link.symlink_to(target)
        with self.assertRaises(OSError):
            DEV.read_private_secret(link)
        missing = self.root / 'missing'
        with self.assertRaises(FileNotFoundError):
            DEV.read_private_secret(missing)
        self.assertFalse(missing.exists())

    def test_invalid_external_values_have_sanitized_errors(self):
        for index, value in enumerate((b'', b'first\nsecond', b'first\0second', b'\xff')):
            with self.subTest(case=index):
                path = self.root / 'invalid'
                path.write_bytes(value)
                path.chmod(0o600)
                with self.assertRaises(RuntimeError) as raised:
                    DEV.read_private_secret(path)
                self.assertFalse(FIXTURE in str(raised.exception))

    def test_descriptors_close_after_validation_failure(self):
        path = self.synthetic_file(mode=0o644)
        close = os.close
        closed = []

        def checked_close(fd):
            close(fd)
            closed.append(fd)

        with mock.patch.object(DEV.os, 'close', side_effect=checked_close):
            with self.assertRaises(RuntimeError):
                DEV.read_private_secret(path)
        self.assertEqual(1, len(closed))
        with self.assertRaises(OSError):
            os.fstat(closed[0])

    def test_configure_reuses_default_and_stop_retains_credentials(self):
        self.prepare_configuration_fixture()
        self.setup.mkdir(mode=0o755)
        self.setup.chmod(0o755)
        cache = self.setup / 'tools/cache'
        cache.mkdir(parents=True)
        cache.chmod(0o755)
        output = io.StringIO()
        with mock.patch.object(DEV.secrets, 'token_hex', return_value=FIXTURE) as generate, \
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            DEV.configure()
            files = [self.run / name for name in ('pd-password', 'pd.env', 'server.env')]
            fingerprints = [hashlib.sha256(path.read_bytes()).digest() for path in files]
            DEV.configure()
            DEV.stop('all')  # The isolated fixture has no PID files or live processes.
        self.assertEqual(1, generate.call_count)
        self.assertEqual(0, len(output.getvalue()))
        self.assertTrue(fingerprints == [hashlib.sha256(path.read_bytes()).digest() for path in files])
        for path in files:
            self.assertEqual(0o600, stat.S_IMODE(path.stat().st_mode))
        for path in (self.run, self.run / 'vermeer', self.run / 'hubble-home',
                     self.run / 'hubble-home/conf', self.run / 'hubble-home/conf/graphs'):
            self.assertEqual(0o700, stat.S_IMODE(path.stat().st_mode))
        self.assertEqual(0o755, stat.S_IMODE(self.setup.stat().st_mode))
        self.assertEqual(0o755, stat.S_IMODE(cache.stat().st_mode))
        for mode in ('master', 'worker'):
            config = (self.run / f'vermeer/{mode}.ini').read_text()
            self.assertIn('pd_peers=["127.0.0.1:8686"]\n', config)

    def test_configure_accepts_a_real_home_below_an_ancestor_alias(self):
        self.prepare_configuration_fixture()
        alias = self.root / 'ancestor-alias'
        alias.symlink_to(self.root)
        aliased_home = alias / self.setup.name
        with mock.patch.multiple(DEV, SETUP=aliased_home, RUN=aliased_home / 'integration'), \
                mock.patch.object(DEV.secrets, 'token_hex', return_value=FIXTURE):
            DEV.configure()
        self.assertTrue((self.run / 'hubble.properties').is_file())

    def test_configure_uses_external_file_without_changing_or_creating_it(self):
        self.prepare_configuration_fixture()
        external = self.synthetic_file(mode=0o400)
        os.environ['VERMEER_PD_PASSWORD_FILE'] = str(external)
        with mock.patch.object(DEV.secrets, 'token_hex') as generate:
            DEV.configure()
        self.assertEqual(0, generate.call_count)
        self.assertEqual(0o400, stat.S_IMODE(external.stat().st_mode))
        self.assertFalse((self.run / 'pd-password').exists())
        external.unlink()
        with self.assertRaises(FileNotFoundError):
            DEV.configure()
        self.assertFalse(external.exists())

    def test_custom_repository_homes_ignore_generated_credentials_only(self):
        git = self.root / 'git-fixture'
        git.mkdir()
        (git / '.gitignore').write_text((SCRIPT.resolve().parents[4] / '.gitignore').read_text())
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null')
        subprocess.run(['git', 'init', '-q', str(git)], env=env, check=True, capture_output=True)
        for path in ('.vermeer-dev/anything', 'custom/home/integration/pd-password',
                     'custom/home/integration/pd.env', 'custom/home/integration/server.env'):
            result = subprocess.run(['git', 'check-ignore', '--no-index', path], cwd=git,
                                    env=env, capture_output=True)
            self.assertEqual(0, result.returncode)
        result = subprocess.run(['git', 'check-ignore', '--no-index',
                                 'hugegraph-hubble/hubble-dist/assembly/travis/vermeer_dev.py'],
                                cwd=git, env=env, capture_output=True)
        self.assertEqual(1, result.returncode)

    def test_relative_home_is_anchored_to_the_invocation_directory(self):
        with mock.patch.dict(os.environ, {'VERMEER_DEV_HOME': 'relative-home'}):
            module = importlib.util.module_from_spec(SPEC)
            SPEC.loader.exec_module(module)
        self.assertEqual(Path.cwd() / 'relative-home', module.SETUP)
        self.assertEqual(module.SETUP / 'integration', module.RUN)

    def test_configure_writes_shell_paths_containing_spaces(self):
        self.prepare_configuration_fixture()
        home = self.root / 'development home'
        run = home / 'integration'
        go = home / 'tools/go'
        with mock.patch.multiple(DEV, SETUP=home, RUN=run, GO=go), \
                mock.patch.object(DEV.secrets, 'token_hex', return_value=FIXTURE):
            DEV.configure()
        result = subprocess.run(
            ['/bin/sh', '-ec', '. "$1"; printf "%s\n" "$GOPATH" "$GOMODCACHE" '
             '"$GOCACHE" "$VERMEER_PD_PASSWORD_FILE" "$PATH"',
             'sh', str(home / 'vermeer-env.sh')],
            env={'PATH': '/usr/bin:/bin'}, text=True, capture_output=True, check=True,
        )
        self.assertEqual(
            [str(home / 'go'), str(home / 'go-mod'), str(home / 'go-build'),
             str(run / 'pd-password'), f'{go}/bin:/usr/bin:/bin'],
            result.stdout.splitlines(),
        )


class RetainedContainerTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.home = self.root / 'dev home'
        self.run = self.home / 'integration'
        self.commands = self.root / 'docker-commands'
        self.response = self.root / 'docker-state.json'
        fake = self.root / 'docker'
        fake.write_text(f'#!{sys.executable}\n' + """
import json
from pathlib import Path
import sys

root = Path(__file__).parent
state = json.loads((root / 'docker-state.json').read_text())
args = sys.argv[1:]
with (root / 'docker-commands').open('a') as log:
    print(json.dumps(args), file=log)
if args[:2] == ['container', 'ls']:
    if state.get('list_failed'):
        sys.exit(1)
    for name, entry in state['containers'].items():
        print('hg-dev-' + name, entry['id'])
elif args[:2] == ['container', 'inspect']:
    entry = next(item for item in state['containers'].values() if item['id'] == args[-1])
    if entry.get('inspect_failed'):
        sys.exit(1)
    assert args[2] == '--format'
    assert all(field in args[3] for field in ('.Config.Image', '.State.Running', '.Mounts'))
    assert '.Config.Env' not in args[3]
    print(json.dumps({key: entry[key] for key in ('image', 'running', 'mounts')}))
elif args[0] == 'inspect':
    # Exercise the previous full-inspect startup path without using Docker.
    entry = state['containers'].get(args[-1].removeprefix('hg-dev-'))
    if entry is None:
        sys.exit(1)
    print(json.dumps([{'Config': {'Image': entry['image']}, 'State': {'Running': entry['running']},
                       'Mounts': entry['mounts']}]))
elif args[0] not in ('run', 'start'):
    sys.exit(2)
""")
        fake.chmod(0o700)
        env = mock.patch.dict(os.environ, {'PATH': str(self.root)}, clear=True)
        env.start()
        self.addCleanup(env.stop)
        paths = mock.patch.multiple(DEV, SETUP=self.home, RUN=self.run, REPO=self.root)
        self.startup = mock.patch.multiple(DEV, configure=mock.DEFAULT, wait_ready=mock.DEFAULT,
                                          process=mock.DEFAULT, process_args=mock.DEFAULT,
                                          request=mock.DEFAULT)
        paths.start()
        self.addCleanup(paths.stop)
        self.handlers = self.startup.start()
        self.addCleanup(self.startup.stop)
        previous_umask = os.umask(0o022)
        self.addCleanup(os.umask, previous_umask)
        self.handlers['request'].return_value = {'auth_enabled': False}

    def retained(self, service, data_dir, destination, running, **overrides):
        return {'id': service + '-fixture-id', 'image': DEV.IMAGES[service], 'running': running,
                'mounts': [{'Type': 'bind', 'Source': str(data_dir), 'Destination': destination}],
                **overrides}

    def run_with(self, containers, **settings):
        self.response.write_text(json.dumps({'containers': containers, **settings}))
        DEV.start()

    def docker_commands(self):
        return [json.loads(line) for line in self.commands.read_text().splitlines()]

    def test_other_home_refuses_start_before_configuration_or_any_container_change(self):
        containers = {
            'pd': self.retained('pd', self.run / 'pd', '/hugegraph-pd/pd_data', False),
            'store': self.retained('store', self.root / 'old-home/integration/store',
                                   '/hugegraph-store/storage', True),
        }
        with self.assertRaisesRegex(RuntimeError, 'hg-dev-store.*VERMEER_DEV_HOME'):
            self.run_with(containers)
        self.handlers['configure'].assert_not_called()
        self.handlers['wait_ready'].assert_not_called()
        self.handlers['request'].assert_not_called()
        self.assertEqual([['container', 'ls'], ['container', 'inspect'], ['container', 'inspect']],
                         [args[:2] for args in self.docker_commands()])

    def test_direct_home_symlink_remains_invalid(self):
        other_home = self.root / 'other-home'
        other_home.mkdir()
        self.home.symlink_to(other_home)
        with self.assertRaisesRegex(RuntimeError, 'VERMEER_DEV_HOME'):
            self.run_with({})
        self.handlers['configure'].assert_not_called()
        self.assertFalse(self.commands.exists())

    def test_untrusted_home_is_rejected_before_container_discovery(self):
        self.home.mkdir()
        self.home.chmod(0o770)
        with mock.patch.object(DEV, 'retained_containers') as discover:
            with self.assertRaisesRegex(RuntimeError, 'must not be writable'):
                DEV.start()
        discover.assert_not_called()
        self.handlers['configure'].assert_not_called()

    def test_integration_symlink_is_rejected_before_configuring_or_discovering(self):
        other = self.root / 'other-integration'
        other.mkdir()
        self.home.mkdir()
        self.run.symlink_to(other)
        with self.assertRaisesRegex(RuntimeError, 'integration.*VERMEER_DEV_HOME'):
            self.run_with({})
        self.handlers['configure'].assert_not_called()
        self.assertFalse(self.commands.exists())
        self.assertEqual([], list(other.iterdir()))

    def test_missing_container_cannot_mount_a_symlinked_data_directory(self):
        old_data = self.root / 'old-home/integration/server-data'
        old_data.mkdir(parents=True)
        sentinel = old_data / 'sentinel'
        sentinel.write_text(FIXTURE)
        self.run.mkdir(parents=True)
        (self.run / 'server-data').symlink_to(old_data)
        containers = {'pd': self.retained('pd', self.run / 'pd', '/hugegraph-pd/pd_data', False)}
        with self.assertRaisesRegex(RuntimeError, 'server-data.*VERMEER_DEV_HOME'):
            self.run_with(containers)
        self.handlers['configure'].assert_not_called()
        self.assertFalse(self.commands.exists())
        self.assertEqual(FIXTURE, sentinel.read_text())

    def test_data_symlink_does_not_make_another_home_container_ours(self):
        old_data = self.root / 'old-home/integration/pd'
        old_data.mkdir(parents=True)
        self.run.mkdir(parents=True)
        (self.run / 'pd').symlink_to(old_data)
        containers = {'pd': self.retained('pd', old_data, '/hugegraph-pd/pd_data', True)}
        with self.assertRaisesRegex(RuntimeError, 'pd.*VERMEER_DEV_HOME'):
            self.run_with(containers)
        self.handlers['configure'].assert_not_called()

    def test_keeps_same_home_containers_and_creates_only_missing_service(self):
        canonical_parent = self.root / 'actual parent'
        canonical_parent.mkdir()
        alias = self.root / 'parent-alias'
        alias.symlink_to(canonical_parent)
        canonical_run = canonical_parent / 'dev home/integration'
        canonical_run.mkdir(parents=True)
        aliased_home = alias / 'dev home'
        containers = {
            'pd': self.retained('pd', canonical_run / 'pd', '/hugegraph-pd/pd_data', True),
            'store': self.retained('store', aliased_home / 'integration/store', '/hugegraph-store/storage', False),
            'pd-unrelated': {'id': 'unrelated-fixture-id'},
        }
        with mock.patch.multiple(DEV, SETUP=aliased_home, RUN=aliased_home / 'integration'):
            self.run_with(containers)
        commands = self.docker_commands()
        self.assertEqual(['container', 'container', 'container', 'start', 'run'],
                         [args[0] for args in commands])
        self.assertEqual(['start', 'store-fixture-id'], commands[-2])
        run = commands[-1]
        self.assertEqual('hg-dev-server', run[run.index('--name') + 1])
        self.assertEqual(f'{canonical_run.resolve()}/server-data:/hugegraph-server/data',
                         run[run.index('-v') + 1])
        self.assertEqual(DEV.IMAGES['server'], run[-1])

    def test_keeps_same_home_container_when_home_ends_in_parent_component(self):
        subdirectory = self.home / 'existing subdirectory'
        subdirectory.mkdir(parents=True)
        pd_data = self.run / 'pd'
        pd_data.mkdir(parents=True)
        selected_home = subdirectory / '..'
        containers = {
            'pd': self.retained('pd', pd_data, '/hugegraph-pd/pd_data', False),
        }
        with mock.patch.multiple(DEV, SETUP=selected_home, RUN=selected_home / 'integration'):
            self.run_with(containers)

        self.handlers['configure'].assert_called_once_with()
        commands = self.docker_commands()
        self.assertEqual(['container', 'container', 'start', 'run', 'run'],
                         [args[0] for args in commands])
        self.assertEqual(['start', 'pd-fixture-id'], commands[2])
        for args, service in zip(commands[3:], ('store', 'server')):
            directory, destination = DEV.CONTAINER_DATA[service]
            self.assertEqual(f'{self.run.resolve() / directory}:{destination}',
                             args[args.index('-v') + 1])

    def test_discovery_failure_does_not_try_to_create_containers(self):
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_with({}, list_failed=True)
        self.handlers['configure'].assert_not_called()
        self.assertEqual([['container', 'ls']], [args[:2] for args in self.docker_commands()])

    def test_inspection_failure_does_not_try_to_create_containers(self):
        containers = {'pd': self.retained('pd', self.run / 'pd', '/hugegraph-pd/pd_data', False,
                                          inspect_failed=True)}
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_with(containers)
        self.handlers['configure'].assert_not_called()
        self.assertEqual([['container', 'ls'], ['container', 'inspect']],
                         [args[:2] for args in self.docker_commands()])

    def test_missing_data_bind_does_not_start_a_retained_service(self):
        containers = {'pd': self.retained('pd', self.run / 'pd', '/hugegraph-pd/pd_data', False,
                                          mounts=[])}
        with self.assertRaisesRegex(RuntimeError, 'hg-dev-pd.*VERMEER_DEV_HOME'):
            self.run_with(containers)
        self.handlers['configure'].assert_not_called()
        self.assertEqual([['container', 'ls'], ['container', 'inspect']],
                         [args[:2] for args in self.docker_commands()])


if __name__ == '__main__':
    unittest.main()
