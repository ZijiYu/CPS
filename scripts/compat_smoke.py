#!/usr/bin/env python3
"""Verify real CPA releases using synthetic credentials and a loopback upstream."""
import argparse
import hashlib
import json
import os
import pathlib
import platform
import re
import subprocess
import tarfile
import tempfile
import urllib.request
import urllib.parse

parser = argparse.ArgumentParser()
parser.add_argument('--version', action='append', required=True)
parser.add_argument('--library', required=True)
args = parser.parse_args()
root = pathlib.Path(__file__).resolve().parents[1]
library = pathlib.Path(args.library).resolve()
system = {'Darwin': 'darwin', 'Linux': 'linux'}[platform.system()]
arches = {'arm64': ('arm64', 'aarch64'), 'aarch64': ('arm64', 'aarch64'), 'x86_64': ('amd64', 'x86_64')}
arch = arches[platform.machine()]

def read(url):
    headers = {'User-Agent': 'CPS-compatibility-test'}
    opener = urllib.request.build_opener()
    if urllib.parse.urlparse(url).hostname == 'api.github.com' and os.environ.get('GH_TOKEN'):
        headers['Authorization'] = 'Bearer ' + os.environ['GH_TOKEN']
        # Metadata requests should never redirect; keep CI credentials on the
        # API origin. Public asset downloads below carry no Authorization.
        class NoRedirect(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, request, fp, code, message, headers, newurl):
                return None
        opener = urllib.request.build_opener(NoRedirect())
    with opener.open(urllib.request.Request(url, headers=headers), timeout=60) as response:
        return response.read()

for version in args.version:
    if not re.fullmatch(r'\d+\.\d+\.\d+', version):
        parser.error('versions must contain three numeric components')
    release = json.loads(read('https://api.github.com/repos/router-for-me/CLIProxyAPI/releases/tags/v' + version))
    assets = release['assets']
    names = [f'CLIProxyAPI_{version}_{system}_{item}.tar.gz' for item in arch]
    asset = next(item for item in assets if item['name'] in names)
    checksum_asset = next(item for item in assets if item['name'].endswith('checksums.txt'))
    lines = read(checksum_asset['browser_download_url']).decode().splitlines()
    expected = next(line.split()[0] for line in lines if line.split()[-1].lstrip('*') == asset['name'])
    data = read(asset['browser_download_url'])
    if hashlib.sha256(data).hexdigest() != expected:
        raise RuntimeError('Official host checksum mismatch')
    with tempfile.TemporaryDirectory(prefix='cps-host-') as directory:
        temp = pathlib.Path(directory)
        archive = temp / 'host.tar.gz'
        archive.write_bytes(data)
        with tarfile.open(archive) as bundle:
            member = next(item for item in bundle.getmembers() if pathlib.PurePosixPath(item.name).name in ('cli-proxy-api', 'CLIProxyAPI') and item.isfile())
            binary = temp / 'cli-proxy-api'
            binary.write_bytes(bundle.extractfile(member).read())
            binary.chmod(0o700)
        print('Testing official CPA', version, system, arch[0], flush=True)
        subprocess.run(['python3', 'scripts/host_smoke.py', str(binary), str(library)], cwd=root, check=True, timeout=60)
        env = os.environ.copy()
        env.update(CPS_TEST_HOST=str(binary), CPS_TEST_LIBRARY=str(library))
        subprocess.run([env.get('GO', 'go'), 'test', '-v', './internal/plugin', '-run', '^TestOfficialHost(AccountSwitchAndMetering|PercentageDeltaSwitchAndMetering|StrictShareRejectsWithoutAttribution)$', '-count=1', '-timeout=3m'], cwd=root, env=env, check=True, timeout=240)
