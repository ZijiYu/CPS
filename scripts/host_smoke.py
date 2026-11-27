#!/usr/bin/env python3
"""Optional real CPA host load/auth/resource test, with no provider credentials.

Usage: python3 scripts/host_smoke.py /path/to/cli-proxy-api /path/to/plugin.dylib
Supported test targets are CPA v8.0.56 and v8.1.7. It uses a temporary loopback port.
"""
import json
import pathlib
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

binary, library = (pathlib.Path(x).resolve() for x in sys.argv[1:3])
pathlib.Path('dist').mkdir(exist_ok=True)
with tempfile.TemporaryDirectory(prefix='host-', dir='dist') as directory:
    root = pathlib.Path(directory).resolve()
    (root/'plugins').mkdir()
    (root/'auth').mkdir()
    shutil.copy2(library, root/'plugins'/library.name)
    with socket.socket() as sock:
        sock.bind(('127.0.0.1',0))
        port = sock.getsockname()[1]
    config = f'''config-version: 8
server:
  host: 127.0.0.1
  port: {port}
management:
  allow-remote: false
  secret-key: cps-local-test-key
  disable-control-panel: true
oauth:
  auth-dir: {json.dumps(str(root/'auth'))}
plugins:
  enabled: true
  dir: {json.dumps(str(root/'plugins'))}
  configs:
    claude-weekly-share:
      enabled: true
      priority: 100
      data_dir: {json.dumps(str(root/'data'))}
'''
    (root/'config.yaml').write_text(config)
    log = (root/'host.log').open('w+')
    process = subprocess.Popen([str(binary),'-config',str(root/'config.yaml'),'--local-model'],cwd=root,stdout=log,stderr=subprocess.STDOUT)
    origin = f'http://127.0.0.1:{port}'
    def request(path, authenticated=True):
        req = urllib.request.Request(origin+path)
        if authenticated:
            req.add_header('Authorization','Bearer cps-local-test-key')
        return urllib.request.urlopen(req,timeout=3)
    try:
        for _ in range(150):
            if process.poll() is not None:
                raise RuntimeError('CPA process stopped')
            try:
                with request('/v0/management/plugins/claude-weekly-share/status') as res:
                    data=json.load(res)
                    assert data['share_percent']==10
                    break
            except (urllib.error.URLError,TimeoutError):
                time.sleep(.1)
        else:
            raise RuntimeError('Plugin status never became ready')
        try:
            request('/v0/management/plugins/claude-weekly-share/status',False)
            raise AssertionError('Unauthenticated management was accepted')
        except urllib.error.HTTPError as error:
            assert error.code in (401,403)
        for name in ['index.html','app.js','style.css']:
            with request('/v0/resource/plugins/claude-weekly-share/'+name,False) as res:
                assert res.status==200 and len(res.read())>100
        with request('/v0/management/plugins') as res:
            data=json.load(res)
            assert 'claude-weekly-share' in json.dumps(data)
        print('PASS: official CPA host loads plugin; management authentication enforced; all UI assets served')
    except Exception:
        log.flush();log.seek(0);print(log.read()[-10000:]);raise
    finally:
        process.terminate()
        try:process.wait(timeout=15)
        except subprocess.TimeoutExpired:process.kill();process.wait()
        log.close()
