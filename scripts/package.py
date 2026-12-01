#!/usr/bin/env python3
"""Build the exact single-library ZIP format required by CPA plugin stores."""
import argparse
import hashlib
import pathlib
import re
import zipfile

p = argparse.ArgumentParser()
p.add_argument('--version', required=True)
p.add_argument('--os', required=True, choices=['darwin', 'linux'])
p.add_argument('--arch', required=True, choices=['arm64', 'amd64'])
a = p.parse_args()
if not re.fullmatch(r'\d+(?:\.\d+){1,3}', a.version):
    p.error('version must be dotted numbers without v')
if a.os == 'darwin' and a.arch != 'arm64':
    p.error('Intel macOS is not supported by this release')
root = pathlib.Path(__file__).resolve().parents[1]
ext = 'dylib' if a.os == 'darwin' else 'so'
lib = root / 'dist' / ('claude-weekly-share.' + ext)
out = root / 'dist' / f'claude-weekly-share_{a.version}_{a.os}_{a.arch}.zip'
with zipfile.ZipFile(out, 'w', zipfile.ZIP_DEFLATED) as z:
    z.write(lib, lib.name)
    z.write(root / 'dist' / 'cps-install', 'cps-install')
    for name in ['LICENSE', 'NOTICE', 'THIRD_PARTY_LICENSES.txt', 'README.md', 'README_EN.md',
                 'configs/example.yaml', 'docs/ARCHITECTURE.md', 'docs/API.md',
                 'docs/CLAUDE-QUOTA.md', 'docs/LEGACY-API-BUDGET.md']:
        z.write(root / name, name)
digest = hashlib.sha256(out.read_bytes()).hexdigest()
(out.parent / f'checksums-{a.os}-{a.arch}.txt').write_text(f'{digest}  {out.name}\n')
print(out.name)
