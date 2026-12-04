"""Isolated Mihomo selector PoC; no subscriptions, TUN, remote networks or host config."""
import json, os, pathlib, shutil, socket, socketserver, subprocess, tempfile, threading, time, urllib.request

CORE = pathlib.Path(os.environ.get('MIHOMO_EXE') or shutil.which('mihomo') or 'mihomo-unavailable')

def readn(sock, n):
    chunks = b''
    while len(chunks) < n:
        part = sock.recv(n-len(chunks))
        if not part: raise EOFError('socket closed')
        chunks += part
    return chunks

class FakeNode(socketserver.BaseRequestHandler):
    def handle(self):
        c=self.request; c.settimeout(3)
        try:
            h=readn(c,2); readn(c,h[1]); c.sendall(b'\x05\x00')
            h=readn(c,4)
            if h[3]==1: readn(c,4)
            elif h[3]==4: readn(c,16)
            elif h[3]==3: readn(c,readn(c,1)[0])
            else: return
            readn(c,2); c.sendall(b'\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x00')
            c.recv(4096); body=self.server.marker.encode(); c.sendall(b'HTTP/1.1 200 OK\r\nContent-Length: '+str(len(body)).encode()+b'\r\nConnection: close\r\n\r\n'+body)
        except (OSError,EOFError): pass

class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address=True
    daemon_threads=True

def free_port():
    with socket.socket() as s: s.bind(('127.0.0.1',0)); return s.getsockname()[1]

def query(port):
    with socket.create_connection(('127.0.0.1',port),2) as s:
        s.settimeout(3); s.sendall(b'\x05\x01\x00'); assert readn(s,2)==b'\x05\x00'
        host=b'example.invalid'; s.sendall(b'\x05\x01\x00\x03'+bytes([len(host)])+host+b'\x00\x50')
        h=readn(s,4)
        if h[1]!=0: raise RuntimeError('SOCKS connect failed')
        if h[3]==1:readn(s,4)
        elif h[3]==4:readn(s,16)
        elif h[3]==3:readn(s,readn(s,1)[0])
        readn(s,2); s.sendall(b'GET / HTTP/1.1\r\nHost: example.invalid\r\nConnection: close\r\n\r\n'); data=b''
        while True:
            b=s.recv(4096)
            if not b:break
            data+=b
        return data.split(b'\r\n\r\n',1)[1].decode()

def main():
    if not CORE.is_file(): raise SystemExit('Set MIHOMO_EXE to an existing Mihomo executable')
    a=Server(('127.0.0.1',0),FakeNode);b=Server(('127.0.0.1',0),FakeNode);a.marker='A';b.marker='B'
    for x in (a,b):threading.Thread(target=x.serve_forever,daemon=True).start()
    cage,host,api=free_port(),free_port(),free_port()
    config=f'''allow-lan: false\nmode: rule\nlog-level: silent\nipv6: false\ntun:\n  enable: false\nexternal-controller: 127.0.0.1:{api}\nsecret: poc-local-only\nproxies:\n  - {{name: A, type: socks5, server: 127.0.0.1, port: {a.server_address[1]}}}\n  - {{name: B, type: socks5, server: 127.0.0.1, port: {b.server_address[1]}}}\nproxy-groups:\n  - {{name: Cage, type: select, proxies: [A, B]}}\n  - {{name: Host, type: select, proxies: [A, B]}}\nlisteners:\n  - {{name: cage-in, type: socks, listen: 127.0.0.1, port: {cage}, proxy: Cage, users: []}}\n  - {{name: host-in, type: socks, listen: 127.0.0.1, port: {host}, proxy: Host, users: []}}\nrules:\n  - MATCH,DIRECT\n'''
    with tempfile.TemporaryDirectory(prefix='proccage-mihomo-poc-') as d:
        base_config = config.replace('  - {name: Cage, type: select, proxies: [A, B]}\n', '').replace(f'  - {{name: cage-in, type: socks, listen: 127.0.0.1, port: {cage}, proxy: Cage, users: []}}\n', '')
        p=pathlib.Path(d)/'config.yaml';p.write_text(base_config,encoding='utf-8')
        proc=subprocess.Popen([str(CORE),'-d',d,'-f',str(p)],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=getattr(subprocess,'CREATE_NO_WINDOW',0))
        try:
            deadline=time.monotonic()+10
            while True:
                if proc.poll() is not None:raise RuntimeError('isolated Mihomo failed to start')
                try:
                    with socket.create_connection(('127.0.0.1',api),.3):break
                except OSError:
                    if time.monotonic()>deadline:raise RuntimeError('isolated controller timeout')
                    time.sleep(.1)
            opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
            def setgroup(group,name):
                req=urllib.request.Request(f'http://127.0.0.1:{api}/proxies/{group}',data=json.dumps({'name':name}).encode(),method='PUT',headers={'Authorization':'Bearer poc-local-only','Content-Type':'application/json'})
                with opener.open(req,timeout=3) as r: assert r.status==204
            def reload_config(payload):
                req=urllib.request.Request(f'http://127.0.0.1:{api}/configs?force=true',data=json.dumps({'payload':payload}).encode(),method='PUT',headers={'Authorization':'Bearer poc-local-only','Content-Type':'application/json'})
                with opener.open(req,timeout=5) as r: assert r.status==204
            assert query(host)=='A'; setgroup('Host','B'); assert query(host)=='B'
            reload_config(config)
            initial=(query(cage),query(host)); print('after adding listener:',initial)
            if initial!=('A','B'):raise RuntimeError('adding dedicated listener changed host selection')
            setgroup('Cage','B');assert (query(cage),query(host))==('B','B')
            setgroup('Host','A');after=(query(cage),query(host));print('after host selection:',after)
            if after!=('B','A'):raise RuntimeError('selectors not independent')
            before_reload=after;reload_config(config);after_reload=(query(cage),query(host));print('reload selection:',before_reload,'->',after_reload)
            if before_reload!=after_reload:raise RuntimeError('reload changed selection')
            print('PASS: isolated provisioning, selector independence and reload')
        finally:
            proc.terminate()
            try:proc.wait(timeout=5)
            except subprocess.TimeoutExpired:proc.kill();proc.wait()
    a.shutdown();b.shutdown();a.server_close();b.server_close()

if __name__=='__main__':main()
