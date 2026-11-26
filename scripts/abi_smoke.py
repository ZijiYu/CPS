#!/usr/bin/env python3
"""Load the real C shared library; no network or real OAuth credentials."""
import base64
import ctypes as c
import json
import pathlib
import sys
import tempfile

class Buffer(c.Structure):
    _fields_ = [('ptr', c.c_void_p), ('len', c.c_size_t)]
HostCall = c.CFUNCTYPE(c.c_int, c.c_void_p, c.c_char_p, c.c_void_p, c.c_size_t, c.POINTER(Buffer))
Free = c.CFUNCTYPE(None, c.c_void_p, c.c_size_t)
PluginCall = c.CFUNCTYPE(c.c_int, c.c_char_p, c.c_void_p, c.c_size_t, c.POINTER(Buffer))
Shutdown = c.CFUNCTYPE(None)
class Host(c.Structure):
    _fields_ = [('version', c.c_uint32), ('ctx', c.c_void_p), ('call', HostCall), ('free', Free)]
class Plugin(c.Structure):
    _fields_ = [('version', c.c_uint32), ('call', PluginCall), ('free', Free), ('shutdown', Shutdown)]

libc = c.CDLL(None)
libc.malloc.argtypes = [c.c_size_t]
libc.malloc.restype = c.c_void_p
libc.free.argtypes = [c.c_void_p]
@HostCall
def host_call(ctx, method, request, size, out):
    result = {'files': []} if method == b'host.auth.list' else {}
    raw = json.dumps({'ok': True, 'result': result}).encode()
    ptr = libc.malloc(len(raw))
    c.memmove(ptr, raw, len(raw))
    out[0].ptr, out[0].len = ptr, len(raw)
    return 0
@Free
def host_free(ptr, size):
    libc.free(ptr)

library = c.CDLL(str(pathlib.Path(sys.argv[1]).resolve()))
library.cliproxy_plugin_init.argtypes = [c.POINTER(Host), c.POINTER(Plugin)]
library.cliproxy_plugin_init.restype = c.c_int
host = Host(1, None, host_call, host_free)
plugin = Plugin()
assert library.cliproxy_plugin_init(c.byref(host), c.byref(plugin)) == 0
assert plugin.version == 1
def call(method, payload):
    raw = json.dumps(payload).encode()
    data = c.create_string_buffer(raw)
    out = Buffer()
    status = plugin.call(method.encode(), data, len(raw), c.byref(out))
    try:
        answer = json.loads(c.string_at(out.ptr, out.len))
    finally:
        plugin.free(out.ptr, out.len)
    assert status == 0 and answer['ok'], answer
    return answer.get('result')

pathlib.Path('dist').mkdir(exist_ok=True)
with tempfile.TemporaryDirectory(prefix='abi-', dir='dist') as directory:
    cfg = ('data_dir: '+json.dumps(str(pathlib.Path(directory).resolve()))+'\n').encode()
    try:
        registration = call('plugin.register', {'schema_version': 10, 'config_yaml': base64.b64encode(cfg).decode()})
        assert registration['capabilities']['scheduler']
        menu = call('management.register', {})
        assert any(x.get('Menu') == 'Claude 周份额' for x in menu['resources'])
        status = call('management.handle', {'Method':'GET','Path':'/v0/management/plugins/claude-weekly-share/status'})
        data = json.loads(base64.b64decode(status['Body']))
        assert data['share_percent'] == 10 and data['accounts'] == []
        denied = call('scheduler.pick', {'Provider':'claude','Model':'claude-test','Candidates':[]})
        assert denied['Reject'] and denied['Handled']
        page = call('management.handle', {'Method':'GET','Path':'/v0/resource/plugins/claude-weekly-share/index.html'})
        assert b'<html lang="zh-CN">' in base64.b64decode(page['Body'])
        print('PASS: native ABI, registration, menu, protected status payload, UI asset, no-budget rejection')
    finally:
        plugin.shutdown()
