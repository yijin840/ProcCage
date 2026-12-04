"""Test coexistence of a narrowly scoped temporary firewall rule and ProxyBridge.
Only managed-test.exe and one public destination are blocked; exact rule removed on exit.
Does not change Clash, system proxy, TUN, or any other application's firewall rules.
"""
import json, os, pathlib, random, subprocess, time, uuid
ROOT=pathlib.Path(__file__).resolve().parents[2];BIN=ROOT/'build'/'bin';POC=BIN/'poc';ENGINE=BIN/'bin'/'ProxyBridge_CLI.exe';MANAGED=POC/'managed-test.exe';CREATE=getattr(subprocess,'CREATE_NO_WINDOW',0)
def command(args):return subprocess.run(args,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=CREATE,timeout=10)
def runclient(port):
 env=os.environ.copy();env['PROCCAGE_POC_SOURCE_PORT']=str(port)
 return subprocess.run([str(MANAGED)],env=env,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=CREATE,timeout=8).returncode

def main():
 name='ProcCage-PoC-'+uuid.uuid4().hex; relay=None;bridge=None; rule=False;port=random.randrange(35000,45000,10)
 try:
  relay=subprocess.Popen([str(POC/'direct-test.exe'),'socks'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=CREATE);time.sleep(1)
  if relay.poll() is not None:raise RuntimeError('test SOCKS relay failed to start')
  bridge=subprocess.Popen([str(ENGINE),'--profile',str(POC/'PROXY.pbprofile'),'--verbose','0'],cwd=str(ENGINE.parent),stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=CREATE);time.sleep(3)
  if bridge.poll() is not None:raise RuntimeError('test engine failed to start')
  before=runclient(port)
  if before!=0:raise RuntimeError('proxy control request failed; test inconclusive')
  add=command(['netsh','advfirewall','firewall','add','rule','name='+name,'dir=out','action=block','program='+str(MANAGED),'remoteip=1.1.1.1','enable=yes','profile=any'])
  if add.returncode:raise RuntimeError('could not create temporary test rule')
  rule=True;time.sleep(.5);protected=runclient(port+1)
  bridge.terminate();bridge.wait(timeout=5);bridge=None;time.sleep(.5);crashed=runclient(port+2)
  print(json.dumps({'proxy_before_rule_ok':before==0,'proxy_with_rule_ok':protected==0,'engine_dead_request_blocked':crashed!=0}))
 finally:
  if bridge and bridge.poll() is None:bridge.terminate();bridge.wait(timeout=5)
  if relay and relay.poll() is None:relay.terminate();relay.wait(timeout=5)
  if rule:
   removed=command(['netsh','advfirewall','firewall','delete','rule','name='+name])
   if removed.returncode:print('TEMPORARY_TEST_RULE_CLEANUP_FAILED: '+name)
if __name__=='__main__':main()
