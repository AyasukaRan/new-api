import http.client
import json
import os
from pathlib import Path
import socket
import tempfile
import threading
import unittest
from unittest.mock import patch

import server


class OperationsTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name)
        self.web = self.root / 'web'
        self.web.mkdir()
        self.old = self.root / 'old'
        self.new = self.root / 'new'
        for source, version in ((self.old, 'old'), (self.new, 'new')):
            source.mkdir()
            (source / 'index.html').write_text('<html>' + version + '</html>')
            (source / (version + '.js')).write_text(version)
        server.publisher.publish(self.web, self.old, 'old')
        self.manifest = self.root / 'manifest.json'
        self.config = {'schema': 1, 'targets': [
            {'target_id': 'lab-web', 'node_name': 'isolated-lab', 'component': 'web', 'adapter': 'static_web',
             'root': str(self.web), 'releases': [
                 {'release_id': version, 'version': version, 'source': str(source),
                  'artifact_digest': server.tree_digest(source, os.getuid())}
                 for source, version in ((self.old, 'old'), (self.new, 'new'))]},
            {'target_id': 'runtime', 'node_name': 'existing-node', 'component': 'gateway', 'adapter': 'observe',
             'report': str(self.root / 'runtime.json')},
        ]}
        self.manifest.write_text(json.dumps(self.config))
        self.operations = server.Operations(self.manifest, self.root / 'state', os.getuid())
        self.counter = 0

    def tearDown(self):
        self.operations.close()
        self.temporary.cleanup()

    def create(self, **overrides):
        self.counter += 1
        target = self.operations.request('GET', '/targets')[0]
        body = {'target_id': 'lab-web', 'release_id': 'new', 'expected_instance': target['active_instance'],
                'request_id': 'create-' + str(self.counter), 'actor_id': 7}
        body.update(overrides)
        return self.operations.request('POST', '/runs', body)

    def action(self, run, action, **overrides):
        self.counter += 1
        body = {'action': action, 'expected_revision': run['revision'], 'request_id': 'action-' + str(self.counter), 'actor_id': 8}
        body.update(overrides)
        return self.operations.request('POST', '/runs/' + run['run_id'] + '/actions', body)

    def joined(self, run):
        for worker in list(self.operations.workers.values()):
            worker.join(timeout=5)
            self.assertFalse(worker.is_alive())
        return self.operations.request('GET', '/runs/' + run['run_id'])

    def test_publish_rollback_preserves_old_assets_and_audit(self):
        run = self.create()
        self.assertEqual(run['status'], 'ready')
        self.assertEqual((self.web / 'current').resolve().name, 'old', 'preflight must not publish')
        self.assertNotIn(str(self.root), json.dumps(run))
        self.action(run, 'apply')
        run = self.joined(run)
        self.assertEqual(run['status'], 'completed')
        self.assertEqual((self.web / 'current').resolve().name, 'new')
        self.assertEqual((self.web / 'retained' / 'old.js').read_text(), 'old')
        self.assertEqual(run['actor_id'], 7)
        self.assertEqual(run['events'][-1]['actor_id'], 8)
        self.action(run, 'rollback')
        run = self.joined(run)
        self.assertEqual(run['status'], 'rolled_back')
        self.assertEqual((self.web / 'current').resolve().name, 'old')
        self.assertEqual((self.web / 'retained' / 'new.js').read_text(), 'new')

    def test_private_daemon_umask_keeps_release_and_retained_directories_readable(self):
        web = self.root / 'restricted-web'
        web.mkdir(mode=0o755)
        for source, version in ((self.old, 'old'), (self.new, 'new')):
            chunks = source / 'assets' / 'nested'
            chunks.mkdir(parents=True)
            (chunks / (version + '.js')).write_text(version)
        previous_umask = os.umask(0o077)
        try:
            server.publisher.publish(web, self.old, 'old')
            server.publisher.publish(web, self.new, 'new')
            server.publisher.publish(web, None, 'old')
        finally:
            os.umask(previous_umask)
        for path in web.rglob('*'):
            if path.is_dir() and not path.is_symlink():
                self.assertEqual(path.stat().st_mode & 0o777, 0o755, str(path.relative_to(web)))
        for version in ('old', 'new'):
            retained = web / 'retained' / 'assets' / 'nested' / (version + '.js')
            self.assertEqual(retained.read_text(), version)
            self.assertEqual(retained.stat().st_mode & 0o777, 0o644)

    def test_idempotency_revision_and_single_active_target(self):
        target = self.operations.request('GET', '/targets')[0]
        body = {'target_id': 'lab-web', 'release_id': 'new', 'expected_instance': target['active_instance'],
                'request_id': 'repeat', 'actor_id': 7}
        run = self.operations.request('POST', '/runs', body)
        self.assertEqual(self.operations.request('POST', '/runs', body)['run_id'], run['run_id'])
        for operation, expected in [
            (lambda: self.operations.request('POST', '/runs', dict(body, actor_id=9)), 'request_reused'),
            (lambda: self.create(), 'target_busy'),
            (lambda: self.action(run, 'apply', expected_revision=99), 'revision_changed'),
        ]:
            with self.assertRaises(server.OperationError) as error:
                operation()
            self.assertEqual(error.exception.code, expected)
        self.assertEqual((self.web / 'current').resolve().name, 'old')

    def test_pause_resume_does_not_activate_until_apply(self):
        run = self.create()
        run = self.action(run, 'pause')
        self.assertEqual(run['allowed_actions'], ['resume'])
        run = self.action(run, 'resume')
        self.assertEqual(run['status'], 'ready')
        self.assertEqual((self.web / 'current').resolve().name, 'old')
        self.action(run, 'apply')
        self.assertEqual(self.joined(run)['status'], 'completed')

    def test_paused_worker_cannot_publish_after_resume(self):
        run = self.create()
        started, release = threading.Event(), threading.Event()
        original = self.operations.preflight

        def held_preflight(*args):
            if threading.current_thread() == threading.main_thread():
                return original(*args)
            started.set()
            if not release.wait(5):
                raise AssertionError('test did not release preflight')
            return original(*args)

        with patch.object(self.operations, 'preflight', side_effect=held_preflight):
            run = self.action(run, 'apply')
            self.assertTrue(started.wait(5))
            run = self.action(run, 'pause')
            run = self.action(run, 'resume')
            release.set()
            run = self.joined(run)
        self.assertEqual(run['status'], 'ready')
        self.assertEqual((self.web / 'current').resolve().name, 'old')
        self.action(run, 'apply')
        self.assertEqual(self.joined(run)['status'], 'completed')

    def test_failed_preflight_and_changed_artifact_cannot_publish(self):
        run = self.create(expected_instance='stale')
        self.assertEqual(run['status'], 'failed')
        self.assertEqual(run['last_error_code'], 'instance_changed')
        self.assertEqual(run['allowed_actions'], [])
        run = self.create()
        (self.new / 'new.js').write_text('changed')
        self.action(run, 'apply')
        run = self.joined(run)
        self.assertEqual(run['status'], 'failed')
        self.assertEqual(run['last_error_code'], 'artifact_changed')
        self.assertEqual((self.web / 'current').resolve().name, 'old')

    def test_existing_publisher_checks_current_under_lock(self):
        with self.assertRaisesRegex(ValueError, 'current release changed'):
            server.publisher.publish(self.web, self.new, 'new', expected_current=self.web / 'releases' / 'unexpected')
        self.assertFalse((self.web / 'releases' / 'new').exists())
        self.assertEqual((self.web / 'current').resolve().name, 'old')

    def test_copied_release_is_verified_before_activation(self):
        run = self.create()
        original = server.publisher.shutil.copytree

        def changed_copy(source, destination, *args, **kwargs):
            result = original(source, destination, *args, **kwargs)
            (destination / 'index.html').write_text('changed during transfer')
            return result

        with patch.object(server.publisher.shutil, 'copytree', side_effect=changed_copy):
            self.action(run, 'apply')
            run = self.joined(run)
        self.assertEqual(run['status'], 'reconciliation_required')
        self.assertEqual(run['last_error_code'], 'artifact_changed')
        self.assertEqual((self.web / 'current').resolve().name, 'old')

    def test_restart_requires_reconciliation_without_replaying_publish(self):
        run = self.create()
        stored = self.operations.data['runs'][run['run_id']]
        stored.update(status='running', phase='switching')
        server.atomic_json(self.operations.path, self.operations.data)
        server.publisher.publish(self.web, self.new, 'new')
        self.operations.close()
        self.operations = server.Operations(self.manifest, self.root / 'state', os.getuid())
        run = self.operations.request('GET', '/runs/' + run['run_id'])
        self.assertEqual(run['status'], 'reconciliation_required')
        self.assertEqual(len(self.operations.workers), 0)
        run = self.action(run, 'resume')
        self.assertEqual(run['status'], 'completed')
        self.assertEqual((self.web / 'current').resolve().name, 'new')

    def test_failed_activation_is_uncertain_and_hides_exception(self):
        run = self.create()
        with patch.object(server.publisher, 'publish', side_effect=RuntimeError('secret source /private/token')):
            self.action(run, 'apply')
            run = self.joined(run)
        self.assertEqual(run['status'], 'reconciliation_required')
        self.assertNotIn('secret', json.dumps(run))
        run = self.action(run, 'resume')
        self.assertEqual(run['status'], 'ready')
        self.assertEqual((self.web / 'current').resolve().name, 'old')

    def test_completion_write_failure_requires_reconciliation(self):
        run = self.create()
        original = server.atomic_json

        def fail_completion(path, value):
            if value['runs'][run['run_id']]['status'] == 'completed':
                raise OSError('cannot persist completion')
            return original(path, value)

        with patch.object(server, 'atomic_json', side_effect=fail_completion):
            self.action(run, 'apply')
            run = self.joined(run)
        self.assertEqual(run['status'], 'reconciliation_required')
        self.assertEqual((self.web / 'current').resolve().name, 'new')
        run = self.action(run, 'resume')
        self.assertEqual(run['status'], 'completed')

    def test_read_only_targets_require_fresh_external_evidence(self):
        target = self.operations.request('GET', '/targets')[1]
        self.assertIsNone(target['runtime_state'])
        self.assertEqual(target['capabilities'], [])
        report = {'target_id': 'runtime', 'observed_at': int(server.time.time()), 'current_version': 'ran-123',
                  'active_instance': 'process-1', 'runtime_state': 'draining', 'active_requests': 4, 'env': 'secret'}
        (self.root / 'runtime.json').write_text(json.dumps(report))
        target = self.operations.request('GET', '/targets')[1]
        self.assertEqual(target['runtime_state'], 'draining')
        self.assertEqual(target['active_requests'], 4)
        self.assertNotIn('secret', json.dumps(target))
        report['observed_at'] -= 100
        (self.root / 'runtime.json').write_text(json.dumps(report))
        self.assertIsNone(self.operations.request('GET', '/targets')[1]['runtime_state'])
        for invalid in ([], None, {'observed_at': True}):
            (self.root / 'runtime.json').write_text(json.dumps(invalid))
            self.assertIsNone(self.operations.request('GET', '/targets')[1]['runtime_state'])

    def test_interrupted_rollback_resumes_with_explicit_rollback_action(self):
        run = self.create()
        self.action(run, 'apply')
        run = self.joined(run)
        with patch.object(server.publisher, 'publish', side_effect=RuntimeError('interrupted')):
            self.action(run, 'rollback')
            run = self.joined(run)
        self.assertEqual(run['status'], 'reconciliation_required')
        run = self.action(run, 'resume')
        self.assertEqual(run['direction'], 'rollback')
        self.assertEqual(run['allowed_actions'], ['rollback', 'pause'])
        self.action(run, 'rollback')
        self.assertEqual(self.joined(run)['status'], 'rolled_back')

    def test_untrusted_inputs_and_symlink_artifacts_are_rejected(self):
        with self.assertRaises(server.OperationError):
            self.create(command='arbitrary')
        with self.assertRaises(server.OperationError):
            self.create(actor_id=True)
        (self.new / 'link').symlink_to(self.old / 'index.html')
        run = self.create()
        self.assertEqual(run['status'], 'failed')
        self.assertEqual(run['last_error_code'], 'unsafe_path')
        self.assertEqual(run['allowed_actions'], [])
        self.manifest.chmod(0o666)
        with self.assertRaises(server.OperationError):
            server.Operations(self.manifest, self.root / 'other-state', os.getuid())

    def test_unix_socket_enforces_peer_uid_and_error_contract(self):
        listener = server.Server(self.root / 'operations.sock', self.operations, [os.getuid()])
        thread = threading.Thread(target=listener.serve_forever)
        thread.start()
        try:
            def request(path, body=None):
                connection = http.client.HTTPConnection('localhost')
                connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                connection.sock.connect(str(self.root / 'operations.sock'))
                connection.request('POST' if body is not None else 'GET', path, body=body)
                response = connection.getresponse()
                result = response.status, json.loads(response.read())
                connection.close()
                return result

            self.assertEqual((self.root / 'operations.sock').stat().st_mode & 0o777, 0o600)
            status, result = request('/targets')
            self.assertEqual(status, 200)
            self.assertTrue(result['success'])
            status, result = request('/runs', '{"actor_id":true}')
            self.assertEqual(status, 400)
            self.assertEqual(result['code'], 'invalid_request')
            listener.allowed_uids = {os.getuid() + 10000}
            status, result = request('/targets')
            self.assertEqual(status, 403)
            self.assertEqual(result['code'], 'peer_forbidden')
        finally:
            listener.shutdown()
            listener.server_close()
            thread.join()


if __name__ == '__main__':
    unittest.main()
