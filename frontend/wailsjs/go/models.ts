export namespace config {
	
	export class App {
	    name: string;
	    exe_path: string;
	    enabled: boolean;
	    scan_dir: boolean;
	    processes: string[];
	
	    static createFrom(source: any = {}) {
	        return new App(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.exe_path = source["exe_path"];
	        this.enabled = source["enabled"];
	        this.scan_dir = source["scan_dir"];
	        this.processes = source["processes"];
	    }
	}

}

export namespace main {
	
	export class ViewState {
	    mode: string;
	    badge: string;
	    clashText: string;
	    clashOK: boolean;
	    region: string;
	    ipLocked: boolean;
	    systemProxy: boolean;
	    tun: boolean;
	    apps: config.App[];
	    engineAlive: boolean;
	    driftFrom: string;
	    driftTo: string;
	    lastError: string;
	    clashPort: number;
	    killSwitch: boolean;
	    blockUDP: boolean;
	    blockIPv6: boolean;
	    silentStart: boolean;
	    egressIP: string;
	    egressRegion: string;
	    egressCity: string;
	    egressOrg: string;
	    egressTimezone: string;
	    egressSource: string;
	    egressCheckedAt: string;
	    egressError: string;
	    nodeGroupReady: boolean;
	    nodeCurrent: string;
	    nodeMembers: string[];
	    nodePort: number;
	    nodeError: string;
	
	    static createFrom(source: any = {}) {
	        return new ViewState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.mode = source["mode"];
	        this.badge = source["badge"];
	        this.clashText = source["clashText"];
	        this.clashOK = source["clashOK"];
	        this.region = source["region"];
	        this.ipLocked = source["ipLocked"];
	        this.systemProxy = source["systemProxy"];
	        this.tun = source["tun"];
	        this.apps = this.convertValues(source["apps"], config.App);
	        this.engineAlive = source["engineAlive"];
	        this.driftFrom = source["driftFrom"];
	        this.driftTo = source["driftTo"];
	        this.lastError = source["lastError"];
	        this.clashPort = source["clashPort"];
	        this.killSwitch = source["killSwitch"];
	        this.blockUDP = source["blockUDP"];
	        this.blockIPv6 = source["blockIPv6"];
	        this.silentStart = source["silentStart"];
	        this.egressIP = source["egressIP"];
	        this.egressRegion = source["egressRegion"];
	        this.egressCity = source["egressCity"];
	        this.egressOrg = source["egressOrg"];
	        this.egressTimezone = source["egressTimezone"];
	        this.egressSource = source["egressSource"];
	        this.egressCheckedAt = source["egressCheckedAt"];
	        this.egressError = source["egressError"];
	        this.nodeGroupReady = source["nodeGroupReady"];
	        this.nodeCurrent = source["nodeCurrent"];
	        this.nodeMembers = source["nodeMembers"];
	        this.nodePort = source["nodePort"];
	        this.nodeError = source["nodeError"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace mihomo {
	
	export class Node {
	    name: string;
	    type: string;
	
	    static createFrom(source: any = {}) {
	        return new Node(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.type = source["type"];
	    }
	}

}

