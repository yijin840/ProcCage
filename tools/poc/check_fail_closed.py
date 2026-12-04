"""Count only test TCP packets after WinDivert interception; no payload is stored.
Run elevated with ProxyBridge stopped. This does not stop Clash or add firewall rules.
"""
import ctypes, json, os, pathlib, random, socket, subprocess, threading, time
ROOT=pathlib.Path(__file__).resolve().parents[2]
BIN=ROOT/'build'/'bin'; POC=BIN/'poc'; ENGINE=BIN/'bin'/'ProxyBridge_CLI.exe'

def main():
    base=random.randrange(30000,45000,20)
    for port in (base,base+1,base+2,base+3):
        with socket.socket() as s:s.bind(('0.0.0.0',port))
    # Reserve without listening so the test proxy remains unavailable.
    unavailable=socket.socket()
    unavailable.setsockopt(socket.SOL_SOCKET,socket.SO_EXCLUSIVEADDRUSE,1)
    unavailable.bind(('127.0.0.1',17897))
    dll=ctypes.WinDLL(str(BIN/'bin'/'WinDivert.dll'),use_last_error=True)
    dll.WinDivertOpen.argtypes=[ctypes.c_char_p,ctypes.c_int,ctypes.c_int16,ctypes.c_uint64];dll.WinDivertOpen.restype=ctypes.c_void_p
    dll.WinDivertRecv.argtypes=[ctypes.c_void_p,ctypes.c_void_p,ctypes.c_uint,ctypes.POINTER(ctypes.c_uint),ctypes.c_void_p];dll.WinDivertRecv.restype=ctypes.c_int
    dll.WinDivertShutdown.argtypes=[ctypes.c_void_p,ctypes.c_int];dll.WinDivertClose.argtypes=[ctypes.c_void_p]
    filt=f'outbound and ip.DstAddr == 1.1.1.1 and tcp.DstPort == 443 and tcp.SrcPort >= {base} and tcp.SrcPort <= {base+3}'
    handle=dll.WinDivertOpen(filt.encode(),0,-1000,1|4)
    if handle in (None,ctypes.c_void_p(-1).value):raise RuntimeError('read-only packet capture unavailable: '+str(ctypes.get_last_error()))
    counts={base:0,base+1:0,base+2:0,base+3:0}
    def collect():
        buf=ctypes.create_string_buffer(65535); addr=ctypes.create_string_buffer(128); size=ctypes.c_uint()
        while dll.WinDivertRecv(handle,buf,len(buf),ctypes.byref(size),addr):
            data=buf.raw[:size.value]
            if len(data)<24:continue
            offset=(data[0]&15)*4
            if len(data)<offset+2:continue
            source=int.from_bytes(data[offset:offset+2],'big')
            if source in counts:counts[source]+=1
    thread=threading.Thread(target=collect,daemon=True);thread.start()
    bridge=None
    try:
        env=os.environ.copy();env['PROCCAGE_POC_SOURCE_PORT']=str(base)
        direct=subprocess.run([str(POC/'direct-test.exe')],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=8)
        time.sleep(.5)
        if counts[base]==0:raise RuntimeError('control packet was not observed; capture result inconclusive')
        bridge=subprocess.Popen([str(ENGINE),'--profile',str(POC/'PROXY.pbprofile'),'--verbose','0'],cwd=str(ENGINE.parent),stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=getattr(subprocess,'CREATE_NO_WINDOW',0))
        time.sleep(3)
        if bridge.poll() is not None:raise RuntimeError('test engine did not stay running')
        exits=[]
        for port in (base+1,base+2):
            env['PROCCAGE_POC_SOURCE_PORT']=str(port)
            result=subprocess.run([str(POC/'managed-test.exe')],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=8);exits.append(result.returncode)
        time.sleep(.5)
        bridge.terminate();bridge.wait(timeout=5);bridge=None
        time.sleep(.5);env['PROCCAGE_POC_SOURCE_PORT']=str(base+3)
        crash=subprocess.run([str(POC/'managed-test.exe')],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=8)
        time.sleep(.5)
        print(json.dumps({'control_packets_observed':counts[base]>0,'control_request_ok':direct.returncode==0,'managed_request_failed':[x!=0 for x in exits],'managed_direct_packets':[counts[base+1],counts[base+2]],'after_engine_exit_direct_packets':counts[base+3],'after_engine_exit_request_ok':crash.returncode==0}))
        if not all(x!=0 for x in exits) or counts[base+1] or counts[base+2]:raise RuntimeError('potential direct egress observed')
    finally:
        if bridge and bridge.poll() is None:bridge.terminate();bridge.wait(timeout=5)
        dll.WinDivertShutdown(handle,1);thread.join(timeout=2);dll.WinDivertClose(handle);unavailable.close()

if __name__=='__main__':main()
