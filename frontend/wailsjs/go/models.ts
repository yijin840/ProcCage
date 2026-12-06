export namespace channel {
	
	export class Issue {
	    kind: string;
	    title: string;
	    detail: string;
	    needsScript: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Issue(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.title = source["title"];
	        this.detail = source["detail"];
	        this.needsScript = source["needsScript"];
	    }
	}

}

export namespace main {
	
	export class AppView {
	    packageFamily?: string;
	    name: string;
	    exePath: string;
	    enabled: boolean;
	    state: string;
	    icon: string;
	    stateText: string;
	    action: string;
	    canStop: boolean;
	
	    static createFrom(source: any = {}) {
	        return new AppView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.packageFamily = source["packageFamily"];
	        this.name = source["name"];
	        this.exePath = source["exePath"];
	        this.enabled = source["enabled"];
	        this.state = source["state"];
	        this.icon = source["icon"];
	        this.stateText = source["stateText"];
	        this.action = source["action"];
	        this.canStop = source["canStop"];
	    }
	}
	export class DedicatedStatus {
	    portChanged: boolean;
	    node: string;
	    port: number;
	    processRunning: boolean;
	    listenerOwned: boolean;
	    exitIP: string;
	
	    static createFrom(source: any = {}) {
	        return new DedicatedStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.portChanged = source["portChanged"];
	        this.node = source["node"];
	        this.port = source["port"];
	        this.processRunning = source["processRunning"];
	        this.listenerOwned = source["listenerOwned"];
	        this.exitIP = source["exitIP"];
	    }
	}
	export class EgressView {
	    baseline: string;
	    changed: boolean;
	    status: string;
	    ip: string;
	    region: string;
	    city: string;
	    country: string;
	    org: string;
	    asn: string;
	    netType: string;
	    source: string;
	    checkedAt: string;
	    stale: boolean;
	    error: string;
	    verifyError: string;
	
	    static createFrom(source: any = {}) {
	        return new EgressView(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.baseline = source["baseline"];
	        this.changed = source["changed"];
	        this.status = source["status"];
	        this.ip = source["ip"];
	        this.region = source["region"];
	        this.city = source["city"];
	        this.country = source["country"];
	        this.org = source["org"];
	        this.asn = source["asn"];
	        this.netType = source["netType"];
	        this.source = source["source"];
	        this.checkedAt = source["checkedAt"];
	        this.stale = source["stale"];
	        this.error = source["error"];
	        this.verifyError = source["verifyError"];
	    }
	}
	export class ViewState {
	    channelStopped: boolean;
	    activeNode: string;
	    corePath: string;
	    egressService: string;
	    guard: string;
	    guardText: string;
	    channelState: string;
	    channelTitle: string;
	    channelDetail: string;
	    needsScript: boolean;
	    issues: channel.Issue[];
	    channelReady: boolean;
	    routingEvidence: string;
	    launchBlockReason: string;
	    guardErrorText: string;
	    nodeSelected: string;
	    nodePending: string;
	    nodeMembers: string[];
	    nodePort: number;
	    nodeError: string;
	    clashConnected: boolean;
	    clashPort: number;
	    connectMode: string;
	    controllerAddr: string;
	    conflict: string;
	    tun: boolean;
	    systemProxy: boolean;
	    engineAlive: boolean;
	    guardRules: number;
	    proxyActive: boolean;
	    proxyNeedsAuth: boolean;
	    proxyError: string;
	    apps: AppView[];
	    egress: EgressView;
	    lastError: string;
	    silentStart: boolean;
	    version: string;
	    migrationNote: string;
	
	    static createFrom(source: any = {}) {
	        return new ViewState(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.channelStopped = source["channelStopped"];
	        this.activeNode = source["activeNode"];
	        this.corePath = source["corePath"];
	        this.egressService = source["egressService"];
	        this.guard = source["guard"];
	        this.guardText = source["guardText"];
	        this.channelState = source["channelState"];
	        this.channelTitle = source["channelTitle"];
	        this.channelDetail = source["channelDetail"];
	        this.needsScript = source["needsScript"];
	        this.issues = this.convertValues(source["issues"], channel.Issue);
	        this.channelReady = source["channelReady"];
	        this.routingEvidence = source["routingEvidence"];
	        this.launchBlockReason = source["launchBlockReason"];
	        this.guardErrorText = source["guardErrorText"];
	        this.nodeSelected = source["nodeSelected"];
	        this.nodePending = source["nodePending"];
	        this.nodeMembers = source["nodeMembers"];
	        this.nodePort = source["nodePort"];
	        this.nodeError = source["nodeError"];
	        this.clashConnected = source["clashConnected"];
	        this.clashPort = source["clashPort"];
	        this.connectMode = source["connectMode"];
	        this.controllerAddr = source["controllerAddr"];
	        this.conflict = source["conflict"];
	        this.tun = source["tun"];
	        this.systemProxy = source["systemProxy"];
	        this.engineAlive = source["engineAlive"];
	        this.guardRules = source["guardRules"];
	        this.proxyActive = source["proxyActive"];
	        this.proxyNeedsAuth = source["proxyNeedsAuth"];
	        this.proxyError = source["proxyError"];
	        this.apps = this.convertValues(source["apps"], AppView);
	        this.egress = this.convertValues(source["egress"], EgressView);
	        this.lastError = source["lastError"];
	        this.silentStart = source["silentStart"];
	        this.version = source["version"];
	        this.migrationNote = source["migrationNote"];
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
	export class DropResult {
	    state: ViewState;
	    added: number;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new DropResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.state = this.convertValues(source["state"], ViewState);
	        this.added = source["added"];
	        this.message = source["message"];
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
	
	export class ResidualReport {
	    ruleCount: number;
	    taskFound: boolean;
	    managed: string[];
	    livePaths: string[];
	    blocked: string;
	
	    static createFrom(source: any = {}) {
	        return new ResidualReport(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ruleCount = source["ruleCount"];
	        this.taskFound = source["taskFound"];
	        this.managed = source["managed"];
	        this.livePaths = source["livePaths"];
	        this.blocked = source["blocked"];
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

