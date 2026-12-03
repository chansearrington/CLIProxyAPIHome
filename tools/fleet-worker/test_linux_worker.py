import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import call, patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import install
import worker


class LinuxWorkerTests(unittest.TestCase):
    def test_inventory_reports_linux_architecture_not_darwin(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            binary = b'fixture executable'
            (root/'cli-proxy-api').write_bytes(binary)
            (root/'install-manifest.json').write_text(json.dumps({
                'core_version': '8.0.29', 'core_sha256': hashlib.sha256(binary).hexdigest(),
                'config_sha256': None, 'home_backup': None,
            }))
            picker = root/'.claude/settings.json'
            picker.parent.mkdir()
            picker.write_text(json.dumps({'env': {'ANTHROPIC_BASE_URL': 'http://127.0.0.1:18317'}}))
            key = root/'.config/cpa-home/client-key'
            key.parent.mkdir(parents=True)
            key.write_text('fixture-key')
            with patch('platform.system', return_value='Linux'), patch('platform.machine', return_value='aarch64'), \
                    patch.object(Path, 'home', return_value=root), \
                    patch.object(worker.catalog_sync, 'fetch_ids', return_value=['claude-opus-5-5']):
                result = worker.inventory({'service_root': str(root)})
                catalog = worker.catalog_sync.reconcile(root, apply=True, client_key=worker.client_key({}))
            self.assertEqual(result['platform'], 'linux/arm64')
            self.assertTrue(result['catalog'])
            self.assertEqual(set(catalog['targets']), {'claude'})
            self.assertEqual(catalog['status'], 'updated')
            self.assertFalse((root/'.openclaw/openclaw.json').exists())

    def test_installer_enables_only_the_user_timer(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ, XDG_CONFIG_HOME=directory), \
                patch.object(install.subprocess, 'run') as run:
            self.assertEqual(install.install_systemd(worker.HERE), 'cpa-home-fleet-worker.timer')
            units = Path(directory)/'systemd/user'
            self.assertIn('ExecStart=/usr/bin/python3 -B "%h/', (units/'cpa-home-fleet-worker.service').read_text())
            self.assertIn('OnUnitInactiveSec=60s', (units/'cpa-home-fleet-worker.timer').read_text())
            self.assertEqual(run.call_args_list, [
                call(['systemctl', '--user', 'daemon-reload'], check=True),
                call(['systemctl', '--user', 'enable', '--now', 'cpa-home-fleet-worker.timer'], check=True),
            ])

    def test_linux_worker_rejects_darwin_archive_before_download(self):
        current = {'platform': 'linux/arm64', 'sha256': 'a'*64}
        release = {'version': '8.0.30', 'sha256': 'b'*64, 'archive_sha256': 'c'*64,
                   'url': 'https://github.com/router-for-me/CLIProxyAPI/releases/download/'
                          'v8.0.30/CLIProxyAPI_8.0.30_darwin_aarch64.tar.gz'}
        with patch.object(worker, 'inventory', return_value=current), patch.object(worker, 'probe'), \
                patch.object(worker.urllib.request, 'urlopen') as download:
            with self.assertRaisesRegex(worker.WorkerError, 'release_platform_mismatch'):
                worker.install_binary({'service_root': '/fixture'},
                                      {'operation': 'upgrade', 'release': release, 'before': current},
                                      Path('/fixture'), None)
            download.assert_not_called()


class LinuxSwapTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.live = self.root/'cli-proxy-api'
        self.staged = self.root/'candidate'
        self.backup = self.root/'cli-proxy-api.8.0.29.bak'
        self.live.write_bytes(b'old')
        self.staged.write_bytes(b'new')
        self.manifest = self.root/'install-manifest.json'
        self.manifest.write_text(json.dumps({'core_version': '8.0.29'}))
        self.env = dict(os.environ, PATH=str(self.root)+os.pathsep+os.environ['PATH'],
                        SYSTEMCTL=str(self.root/'systemctl'), CURL=str(self.root/'curl'),
                        FLEET_NODE_SYSTEMD='1', LAUNCHCTL='/usr/bin/false',
                        FROM_VERSION='8.0.29', FROM_SHA256=hashlib.sha256(b'old').hexdigest(), FROM_SIZE='3',
                        TO_VERSION='8.0.30', TO_SHA256=hashlib.sha256(b'new').hexdigest(), TO_SIZE='3',
                        TO_COMMIT='fixture', SERVICE_ROOT=str(self.root), NEW_PATH=str(self.staged),
                        READY_TIMEOUT_S='1', POLL_INTERVAL_S='1')
        self.command('sleep', '#!/bin/sh\nexit 0\n')
        self.command('timeout', '#!/bin/sh\nshift\nexec "$@"\n')
        self.command('curl', '''#!/bin/sh
if [ -f shadow ]; then
  cat shadow
else
  printf '{"ready":true}\\n'
fi
''')
        self.command('systemctl', '''#!/bin/sh
case "$*" in
  '--user restart cpa-home-node.service')
    echo restart >> restarts
    if [ -f bad-candidate ] && [ "$(cat cli-proxy-api)" = new ]; then
      echo wrong > running
    else
      cp cli-proxy-api running
    fi ;;
  '--user is-active --quiet cpa-home-node.service') test -f running ;;
  '--user show -p MainPID --value cpa-home-node.service') echo 4242 ;;
  *) exit 1 ;;
esac
''')
        self.command('sha256sum', f'''#!{sys.executable}
import hashlib, sys
from pathlib import Path
path = sys.argv[1]
if path == '/proc/5151/exe' or (path == '/proc/4242/exe' and not Path('shadow').exists()):
    path = 'running'
print(hashlib.sha256(Path(path).read_bytes()).hexdigest(), path)
''')

    def command(self, name, content):
        path = self.root/name
        path.write_text(content)
        path.chmod(0o700)

    def swap(self, **overrides):
        result = subprocess.run(['/bin/sh', str(worker.HERE/'upgrade-node-core.sh')],
                                env=dict(self.env, **overrides), capture_output=True, text=True, timeout=10)
        return result.returncode, result.stdout+result.stderr

    def test_forward_and_explicit_rollback_use_verified_backup(self):
        rc, output = self.swap()
        self.assertEqual(rc, 0, output)
        self.assertEqual(self.backup.read_bytes(), b'old')
        self.assertEqual(self.live.read_bytes(), b'new')
        self.assertEqual(json.loads(self.manifest.read_text())['core_version'], '8.0.30')
        rc, output = self.swap(ROLLBACK_ONLY='1')
        self.assertEqual(rc, 3, output)
        self.assertEqual(self.live.read_bytes(), b'old')
        self.assertEqual((self.root/'running').read_bytes(), b'old')
        self.assertEqual((self.root/'restarts').read_text().splitlines(), ['restart', 'restart'])

    def test_shadow_worker_verifies_cpa_child_not_systemd_main_pid(self):
        (self.root/'shadow').write_text(json.dumps({'ready': True, 'supervisor_pid': 4242, 'cpa_pid': 5151}))
        rc, output = self.swap()
        self.assertEqual(rc, 0, output)
        self.assertEqual((self.root/'running').read_bytes(), b'new')

    def test_ready_endpoint_cannot_hide_wrong_running_binary(self):
        (self.root/'bad-candidate').touch()
        rc, output = self.swap()
        self.assertEqual(rc, 3, output)
        self.assertIn('not_ready_timeout', output)
        self.assertEqual(self.live.read_bytes(), b'old')
        self.assertEqual((self.root/'running').read_bytes(), b'old')

    def test_corrupt_backup_is_not_installed(self):
        rc, output = self.swap()
        self.assertEqual(rc, 0, output)
        self.backup.write_bytes(b'bad')
        rc, output = self.swap(ROLLBACK_ONLY='1')
        self.assertEqual(rc, 4, output)
        self.assertIn('backup_sha_mismatch', output)
        self.assertEqual(self.live.read_bytes(), b'new')
