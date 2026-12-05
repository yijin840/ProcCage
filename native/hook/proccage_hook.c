// proccage_hook.dll - user-mode inline hook PoC for ProcCage.
//
// Hooks, using MinHook (inline / export-entry hooks, NOT IAT):
//   * ConnectEx      - the path Go's net.Dial actually uses on Windows
//   * connect        - the classic path, kept for coverage
//   * GetAddrInfoW   - one DNS entry point; other resolvers require coverage
//   * CreateProcessW - child processes inherit the injection
//
// Why inline and not IAT: Go does not list ws2_32 functions in its PE import
// table. It resolves them at runtime via LoadLibrary + GetProcAddress and
// calls through its own asmstdcall trampoline, so rewriting the IAT has no
// effect. Patching the function body at the ws2_32 export entry does work.
//
// Why no synchronous SOCKS5 handshake inside the hook: ConnectEx is called on
// an overlapped socket. Blocking inside the hook to perform a handshake can
// deadlock against the IOCP completion the caller is waiting for. Instead the
// hook records (local source port -> original destination) for the relay and
// rewrites the destination to 127.0.0.1:<relay port>, then lets the original
// ConnectEx run so the overlapped I/O stays native. The relay performs the
// upstream SOCKS5 handshake out of band.

#ifndef _WIN32_WINNT
#define _WIN32_WINNT 0x0600
#endif
#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#include <tlhelp32.h>
#include <windns.h>
#include <stdio.h>

#include "MinHook.h"

/* MinGW ignores this MSVC directive; ws2_32 is linked explicitly on the
   gcc command line. Kept so the same file can also build under MSVC. */
#pragma comment(lib, "ws2_32.lib")

/* ---------- shared mapping with the relay ---------- */

#define MAP_NAME      L"ProcCageHookMap"
#define MAX_ENTRIES   512

typedef struct {
    USHORT  localPort;      /* source port already bound on the client socket */
    USHORT  origPort;
    ULONG   origAddr;       /* network byte order IPv4 */
    CHAR    origHost[256];  /* set when the destination was a hostname */
    LONG    inUse;
    ULONG   seq;            /* insertion order, used to recycle the oldest row */
} MapEntry;

/* Fake-IP -> hostname table, shared with the relay so the upstream SOCKS5
   CONNECT can carry the original domain (ATYP=0x03) instead of the fake IP. */
#define FAKE_SLOTS 4096

typedef struct {
    ULONG fake;
    CHAR  host[256];
    ULONG seq;      /* insertion order, used to evict the oldest entry */
    LONG  inUse;
} FakeSlot;

#define MAX_HOSTS 128

typedef struct {
    USHORT  relayPort;
    LONG    relayReady;
    LONG    entryCount;
    LONG    dnsPort;        /* local UDP port that synthesises DNS answers */
    LONG    blockUDP;       /* drop non-loopback UDP */
    LONG    blockIPv6;      /* refuse IPv6 connects */
    LONG    fakeDNS;        /* answer DNS with Fake-IP */
    LONG    fakeSeq;        /* shared allocator counter */
    LONG    fakeClock;      /* shared LRU counter; a hit bumps an entry's seq */
    LONG    entrySeq;       /* shared insertion counter for MapEntry rows */
    MapEntry entries[MAX_ENTRIES];
    FakeSlot fake[FAKE_SLOTS];
} SharedState;

static SharedState *g_state = NULL;
static HANDLE       g_map   = NULL;
static HMODULE      g_self  = NULL;
static BOOL         g_lockReady = FALSE;

/* Two locks, both required, always taken in this order:
 *
 *   g_lock  (CRITICAL_SECTION) - serialises threads inside THIS process.
 *   g_mutex (named mutex)      - serialises processes against the relay.
 *
 * The critical section alone is not enough: the hook lives in every managed
 * process while the relay lives in ProcCage, so a process-local lock lets two
 * writers interleave and hand the same Fake-IP to two different hosts. A named
 * mutex is the only kernel object both sides can share by name.
 *
 * Order matters. Taking g_mutex first would let a goroutine picked by the Go
 * scheduler on the same OS thread re-enter it (a mutex is recursive for its
 * owner) and skip the mutual exclusion entirely, so the process-local lock is
 * always acquired first. */
#define LOCK_NAME L"ProcCageHookMapLock"

static CRITICAL_SECTION g_lock;
static HANDLE           g_mutex = NULL;

/* lockShared returns FALSE when the kernel mutex is unavailable, which means
 * the shared block cannot be touched safely. Every caller treats that as "no
 * mapping possible" and fails the operation rather than writing unsynchronised.
 *
 * WAIT_ABANDONED means the previous owner died while holding the mutex (a
 * managed process was killed). Windows transfers ownership to us in that case,
 * so it must be accepted as success: treating it as failure would make every
 * other participant time out for as long as the abandoned lock is referenced,
 * turning one killed process into a machine-wide stall. */
static BOOL lockShared(void) {
    DWORD rc;
    if (!g_mutex) return FALSE;
    rc = WaitForSingleObject(g_mutex, 5000);
    return rc == WAIT_OBJECT_0 || rc == WAIT_ABANDONED;
}

static void unlockShared(void) {
    if (g_mutex) ReleaseMutex(g_mutex);
}

/* ---------- original function pointers ---------- */

typedef BOOL (WSAAPI *PFN_ConnectEx)(
    SOCKET s, const struct sockaddr FAR *name, int namelen,
    PVOID lpSendBuffer, DWORD dwSendDataLength, LPDWORD lpdwBytesSent,
    LPOVERLAPPED lpOverlapped);

typedef int (WSAAPI *PFN_connect)(
    SOCKET s, const struct sockaddr FAR *name, int namelen);

typedef INT (WSAAPI *PFN_GetAddrInfoW)(
    PCWSTR pNodeName, PCWSTR pServiceName,
    const ADDRINFOW *pHints, PADDRINFOW *ppResult);

typedef INT (WSAAPI *PFN_GetAddrInfoExW)(
    PCWSTR name, PCWSTR service, DWORD nameSpace, LPGUID nspId,
    const ADDRINFOEXW *hints, PADDRINFOEXW *result, PTIMEVAL timeout,
    LPOVERLAPPED overlapped, LPLOOKUPSERVICE_COMPLETION_ROUTINE completion,
    LPHANDLE nameHandle);

typedef int (WSAAPI *PFN_WSAIoctl)(
    SOCKET s, DWORD dwIoControlCode, LPVOID lpvInBuffer, DWORD cbInBuffer,
    LPVOID lpvOutBuffer, DWORD cbOutBuffer, LPDWORD lpcbBytesReturned,
    LPWSAOVERLAPPED lpOverlapped, LPWSAOVERLAPPED_COMPLETION_ROUTINE lpCompletionRoutine);

typedef int (WSAAPI *PFN_sendto)(
    SOCKET s, const char FAR *buf, int len, int flags,
    const struct sockaddr FAR *to, int tolen);

typedef int (WSAAPI *PFN_WSASendTo)(
    SOCKET s, LPWSABUF lpBuffers, DWORD dwBufferCount,
    LPDWORD lpNumberOfBytesSent, DWORD dwFlags,
    const struct sockaddr FAR *lpTo, int iToLen,
    LPWSAOVERLAPPED lpOverlapped,
    LPWSAOVERLAPPED_COMPLETION_ROUTINE lpCompletionRoutine);

/* Typed with DNS_RECORDW explicitly, not the PDNS_RECORD alias. Without
   UNICODE defined this MinGW windns.h makes DnsQuery_W's own prototype use
   PDNS_RECORD -> DNS_RECORDA, so declaring the pointer through the system
   signature would mis-type the wide record list this hook actually produces. */
typedef DNS_STATUS (WINAPI *PFN_DnsQuery_W)(
    PCWSTR pszName, WORD wType, DWORD Options,
    PVOID pExtra, PDNS_RECORDW *ppQueryResultsSet, PVOID *pReserved);

typedef DNS_STATUS (WINAPI *PFN_DnsQuery_A)(
    PCSTR name, WORD type, DWORD options,
    PVOID extra, PDNS_RECORDA *results, PVOID *reserved);

/* This MinGW windns.h ships DNS_QUERY_RESULT but not DNS_QUERY_REQUEST, so the
   request structure is declared here. The size assertion below turns a
   mistaken layout into a compile error rather than silent corruption. */
typedef struct _DNS_QUERY_REQUEST_LOCAL {
    ULONG Version;
    PCWSTR QueryName;
    WORD QueryType;
    ULONG64 QueryOptions;
    PVOID pDnsServerList;
    ULONG InterfaceIndex;
    PVOID pQueryCompletionCallback;
    PVOID pQueryContext;
} DNS_QUERY_REQUEST_LOCAL, *PDNS_QUERY_REQUEST_LOCAL;

typedef char dns_query_request_size_check[
    (sizeof(DNS_QUERY_REQUEST_LOCAL) == 64) ? 1 : -1];
typedef char dns_query_request_type_off_check[
    (offsetof(DNS_QUERY_REQUEST_LOCAL, QueryType) == 16) ? 1 : -1];
typedef char dns_query_request_context_off_check[
    (offsetof(DNS_QUERY_REQUEST_LOCAL, pQueryContext) == 56) ? 1 : -1];

typedef DNS_STATUS (WINAPI *PFN_DnsQueryEx)(
    PDNS_QUERY_REQUEST_LOCAL pQueryRequest,
    PDNS_QUERY_RESULT pQueryResults,
    PVOID pCancelHandle);

typedef BOOL (WINAPI *PFN_CreateProcessW)(
    LPCWSTR lpApplicationName, LPWSTR lpCommandLine,
    LPSECURITY_ATTRIBUTES lpProcessAttributes,
    LPSECURITY_ATTRIBUTES lpThreadAttributes,
    BOOL bInheritHandles, DWORD dwCreationFlags,
    LPVOID lpEnvironment, LPCWSTR lpCurrentDirectory,
    LPSTARTUPINFOW lpStartupInfo, LPPROCESS_INFORMATION lpProcessInformation);

static PFN_ConnectEx      g_origConnectEx     = NULL;
static PFN_connect        g_origConnect       = NULL;
static PFN_GetAddrInfoW   g_origGetAddrInfoW  = NULL;
static PFN_GetAddrInfoExW g_origGetAddrInfoExW = NULL;
static PFN_CreateProcessW g_origCreateProcessW = NULL;
static PFN_WSAIoctl       g_origWSAIoctl      = NULL;
static PFN_sendto         g_origSendTo        = NULL;
static PFN_WSASendTo      g_origWSASendTo     = NULL;
static PFN_DnsQuery_W     g_origDnsQueryW     = NULL;
static PFN_DnsQuery_A     g_origDnsQueryA     = NULL;
static PFN_DnsQuery_A     g_origDnsQueryUTF8  = NULL;
static PFN_DnsQueryEx     g_origDnsQueryEx    = NULL;

/* GUID of ConnectEx, as used by SIO_GET_EXTENSION_FUNCTION_POINTER. */
static const GUID kConnectExGuid =
    {0x25a207b9, 0xddf3, 0x4660,
     {0x8e, 0xe9, 0x76, 0xe5, 0x8c, 0x74, 0x06, 0x3e}};

/* SIO_GET_EXTENSION_FUNCTION_POINTER */
#ifndef SIO_GET_EXTENSION_FUNCTION_POINTER
#define SIO_GET_EXTENSION_FUNCTION_POINTER _WSAIOW(IOC_OUT, 6)
#endif

/* ---------- logging ---------- */

static void hooklog(const char *fmt, ...) {
    char path[MAX_PATH];
    char line[1024];
    va_list ap;

    /* Log next to the DLL so a path containing the user name is never baked in. */
    GetModuleFileNameA(g_self, path, MAX_PATH);
    char *slash = strrchr(path, '\\');
    if (slash) strcpy(slash + 1, "proccage_hook.log");
    else strcpy(path, "proccage_hook.log");

    va_start(ap, fmt);
    vsnprintf(line, sizeof(line), fmt, ap);
    va_end(ap);

    FILE *f = fopen(path, "a");
    if (!f) return;
    fprintf(f, "%s\n", line);
    fclose(f);
}

/* ---------- shared state helpers ---------- */

/* Records (localPort -> original destination) for the relay to recover.
 *
 * Overwrite semantics, not append. A socket can call connect twice (retry, or
 * a UDP socket re-pointed at a new peer) and the source port stays the same, so
 * appending would leave two entries with the same localPort. The relay's lookup
 * returns the first match, so the connection would be proxied to the stale
 * destination. Updating the existing slot keeps one row per port.
 *
 * Slots are also recycled oldest-first when full, so a long-running process
 * whose connections were killed without the relay releasing them cannot wedge
 * the table permanently. */
static int registerMapping(USHORT localPort, const struct sockaddr *name, const char *host) {
    if (!g_state || !g_state->relayReady) return 0;

    const struct sockaddr_in *in = (const struct sockaddr_in *)name;

    /* Lock order matches lockShared's contract: process-local first, then the
     * cross-process mutex. Reversing it lets a thread that already holds the
     * mutex re-enter it (it is recursive for its owner) and skip exclusion. */
    EnterCriticalSection(&g_lock);
    if (!lockShared()) {
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    int slot = -1;
    ULONG oldestSeq = 0xFFFFFFFFu;
    int oldestIdx = -1;

    for (int i = 0; i < MAX_ENTRIES; i++) {
        MapEntry *e = &g_state->entries[i];
        if (e->inUse) {
            if (e->localPort == localPort) { slot = i; break; }
            if (e->seq < oldestSeq) { oldestSeq = e->seq; oldestIdx = i; }
        } else if (slot < 0) {
            slot = i;   /* remember the first free slot, keep scanning for a dup */
        }
    }

    /* No duplicate and no free slot: reuse the oldest row. */
    if (slot < 0) slot = oldestIdx;
    if (slot < 0) {
        unlockShared();
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    MapEntry *e = &g_state->entries[slot];
    LONG wasInUse = e->inUse;
    e->localPort = localPort;
    e->origPort  = ntohs(in->sin_port);
    e->origAddr  = in->sin_addr.s_addr;
    if (host) {
        strncpy(e->origHost, host, sizeof(e->origHost) - 1);
        e->origHost[sizeof(e->origHost) - 1] = '\0';
    } else {
        e->origHost[0] = '\0';
    }
    e->seq   = ++g_state->entrySeq;
    e->inUse = 1;
    if (!wasInUse) InterlockedIncrement(&g_state->entryCount);

    unlockShared();
    LeaveCriticalSection(&g_lock);
    return 1;
}

/* Fake-IP pool: 198.18.0.0/15 is reserved for benchmarking and never
   routable, so a fake address can never collide with a real destination.
   The table is fixed-size: a long-running process cannot grow it.

   Eviction is least-recently-used, not a ring cursor. A ring overwrites
   whatever slot comes next, which after a burst of lookups for other names can
   be the row just handed to a connection that has not connected yet; the relay
   would then find no hostname for the address and dial a bare 198.18.x.x.
   Bumping seq on a hit keeps the mappings that are actually in demand.

   Allocation is coordinated through the shared block rather than per-process
   state: the hook and the relay would otherwise hand out different fake
   addresses for the same hostname and corrupt the mapping. The lookup is a
   plain linear scan over 4096 slots; DNS is infrequent enough that this is
   cheaper than keeping a second hash index consistent across processes. */
static ULONG fakeForHost(const char *host) {
    ULONG fake = 0;
    int idx;

    if (!host || !host[0] || strlen(host) >= 255) return 0;

    /* Process-local lock first, then the cross-process mutex, matching
     * lockShared's documented order. */
    EnterCriticalSection(&g_lock);
    if (!lockShared()) {
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    if (!g_state) {
        unlockShared();
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    for (int i = 0; i < FAKE_SLOTS; i++) {
        FakeSlot *s = &g_state->fake[i];
        if (s->inUse && strcmp(s->host, host) == 0) {
            /* Refresh so a hot mapping is not the next eviction victim. */
            s->seq = (ULONG)++g_state->fakeClock;
            fake = s->fake;
            unlockShared();
            LeaveCriticalSection(&g_lock);
            return fake;
        }
    }

    /* Free slot first, otherwise the least recently used row. */
    idx = -1;
    for (int i = 0; i < FAKE_SLOTS; i++) {
        if (!g_state->fake[i].inUse) { idx = i; break; }
    }
    if (idx < 0) {
        ULONG oldest = 0;
        for (int i = 0; i < FAKE_SLOTS; i++) {
            if (idx < 0 || g_state->fake[i].seq < oldest) {
                oldest = g_state->fake[i].seq;
                idx = i;
            }
        }
    }
    if (idx < 0) {
        unlockShared();
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    /* Unsigned arithmetic: the shared counter is a signed LONG and wraps
       negative in a long-running process, which would otherwise feed a
       negative value into the address computation. */
    ULONG seq = (ULONG)++g_state->fakeSeq;
    ULONG r = seq % 131072;       /* 198.18.0.0/15 holds 131072 addresses */
    if (r == 0) r = 1;            /* skip 198.18.0.0 itself */
    fake = htonl((198UL << 24) | ((18UL + (r / 65536)) << 16) |
                 (((r / 256) % 256) << 8) | (r % 256));

    FakeSlot *s = &g_state->fake[idx];
    s->fake = fake;
    memset(s->host, 0, sizeof(s->host));
    strncpy(s->host, host, sizeof(s->host) - 1);
    s->seq = (ULONG)++g_state->fakeClock;
    s->inUse = 1;

    unlockShared();
    LeaveCriticalSection(&g_lock);
    return fake;
}

/* ---------- hooks ---------- */

/* Forward declaration: HookedWSAIoctl substitutes this pointer. */
static BOOL WSAAPI HookedConnectEx(
    SOCKET s, const struct sockaddr FAR *name, int namelen,
    PVOID lpSendBuffer, DWORD dwSendDataLength, LPDWORD lpdwBytesSent,
    LPOVERLAPPED lpOverlapped);

/* ConnectEx is not a DLL export. Go obtains its address by calling
   WSAIoctl(SIO_GET_EXTENSION_FUNCTION_POINTER) with the ConnectEx GUID, then
   calls that raw function pointer directly. Hooking the ws2_32 export of
   connect/connectex therefore misses Go entirely. Intercepting WSAIoctl and
   swapping the returned pointer is the reliable insertion point. */
static int WSAAPI HookedWSAIoctl(
    SOCKET s, DWORD dwIoControlCode, LPVOID lpvInBuffer, DWORD cbInBuffer,
    LPVOID lpvOutBuffer, DWORD cbOutBuffer, LPDWORD lpcbBytesReturned,
    LPWSAOVERLAPPED lpOverlapped, LPWSAOVERLAPPED_COMPLETION_ROUTINE lpCompletionRoutine)
{
    int rc = g_origWSAIoctl(s, dwIoControlCode, lpvInBuffer, cbInBuffer,
                            lpvOutBuffer, cbOutBuffer, lpcbBytesReturned,
                            lpOverlapped, lpCompletionRoutine);

    if (rc == 0 &&
        dwIoControlCode == SIO_GET_EXTENSION_FUNCTION_POINTER &&
        lpvInBuffer && cbInBuffer >= sizeof(GUID) &&
        lpvOutBuffer && cbOutBuffer >= sizeof(void *) &&
        !lpOverlapped &&
        memcmp(lpvInBuffer, &kConnectExGuid, sizeof(GUID)) == 0) {

        PFN_ConnectEx real = *(PFN_ConnectEx *)lpvOutBuffer;
        if (real && real != (PFN_ConnectEx)&HookedConnectEx) {
            g_origConnectEx = real;
            hooklog("[hook] WSAIoctl returned ConnectEx=%p, substituting hook", (void *)real);
        }
        *(PFN_ConnectEx *)lpvOutBuffer = (PFN_ConnectEx)&HookedConnectEx;
    }
    return rc;
}

/* Ensures the socket has a local port to key the mapping on.
 *
 * Go binds before connecting, but C/C++/Python/Node/curl typically call
 * connect() straight after socket(), where getsockname reports port 0. Without
 * a real port there is no key for the relay to look the destination up by, and
 * the old code silently fell through to a direct connection. Binding to
 * 127.0.0.1:0 makes the OS pick an ephemeral port; the connection is then
 * rewritten to the relay anyway, so the local address is never used to reach
 * anything. */
static BOOL ensureLocalPort(SOCKET s, USHORT *localPort) {
    struct sockaddr_storage peer;
    int peerLen = sizeof(peer);

    *localPort = 0;
    if (getsockname(s, (struct sockaddr *)&peer, &peerLen) == 0) {
        *localPort = ntohs(((struct sockaddr_in *)&peer)->sin_port);
        if (*localPort != 0) return TRUE;
    }

    struct sockaddr_in any;
    memset(&any, 0, sizeof(any));
    any.sin_family = AF_INET;
    any.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    any.sin_port = 0;
    if (bind(s, (const struct sockaddr *)&any, sizeof(any)) != 0) {
        hooklog("[hook] ensureLocalPort: bind failed err=%d", WSAGetLastError());
        return FALSE;
    }

    peerLen = sizeof(peer);
    if (getsockname(s, (struct sockaddr *)&peer, &peerLen) != 0) return FALSE;
    *localPort = ntohs(((struct sockaddr_in *)&peer)->sin_port);
    return *localPort != 0;
}

static BOOL WSAAPI HookedConnectEx(
    SOCKET s, const struct sockaddr FAR *name, int namelen,
    PVOID lpSendBuffer, DWORD dwSendDataLength, LPDWORD lpdwBytesSent,
    LPOVERLAPPED lpOverlapped)
{
    struct sockaddr_in rewritten;
    USHORT localPort = 0;

    if (name && name->sa_family == AF_INET6 && g_state && g_state->blockIPv6) {
        hooklog("[hook] ConnectEx: IPv6 blocked");
        WSASetLastError(WSAEAFNOSUPPORT);
        return FALSE;
    }

    if (name && name->sa_family == AF_INET &&
        namelen >= (int)sizeof(struct sockaddr_in)) {

        const struct sockaddr_in *in = (const struct sockaddr_in *)name;
        int isLoopback = ((ntohl(in->sin_addr.s_addr) >> 24) == 127);

        /* Loopback is left alone: the relay itself and local services must
         * work. Every other IPv4 destination must go through the relay or not
         * at all. There is no branch here that calls the original with the
         * caller's address, because that would be an unproxied connection. */
        if (!isLoopback) {
            if (!g_state || !g_state->relayReady) {
                hooklog("[hook] ConnectEx: relay not ready, failing closed");
                WSASetLastError(WSAECONNREFUSED);
                return FALSE;
            }
            if (!ensureLocalPort(s, &localPort) ||
                !registerMapping(localPort, name, NULL)) {
                hooklog("[hook] ConnectEx: no mapping slot, failing closed");
                WSASetLastError(WSAECONNREFUSED);
                return FALSE;
            }
            if (!g_origConnectEx) {
                hooklog("[hook] ConnectEx: original unavailable, failing closed");
                WSASetLastError(WSAECONNREFUSED);
                return FALSE;
            }

            rewritten = *in;
            rewritten.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
            rewritten.sin_port = htons(g_state->relayPort);

            hooklog("[hook] ConnectEx s=%llu localPort=%u orig=%u.%u.%u.%u:%u -> 127.0.0.1:%u",
                 (unsigned long long)s, localPort,
                 (ntohl(in->sin_addr.s_addr) >> 24) & 0xFF,
                 (ntohl(in->sin_addr.s_addr) >> 16) & 0xFF,
                 (ntohl(in->sin_addr.s_addr) >> 8) & 0xFF,
                 ntohl(in->sin_addr.s_addr) & 0xFF,
                 ntohs(in->sin_port), g_state->relayPort);

            return g_origConnectEx(s, (const struct sockaddr *)&rewritten,
                                   sizeof(rewritten), lpSendBuffer, dwSendDataLength,
                                   lpdwBytesSent, lpOverlapped);
        }
    }

    /* If the original pointer was never captured (e.g. the caller obtained
       ConnectEx through another route), fail closed rather than falling
       through to an uninitialised pointer. */
    if (!g_origConnectEx) {
        hooklog("[hook] ConnectEx original pointer unavailable, failing");
        WSASetLastError(WSAECONNREFUSED);
        return FALSE;
    }
    return g_origConnectEx(s, name, namelen, lpSendBuffer, dwSendDataLength,
                           lpdwBytesSent, lpOverlapped);
}

static int WSAAPI HookedConnect(SOCKET s, const struct sockaddr FAR *name, int namelen) {
    struct sockaddr_in rewritten;
    USHORT localPort = 0;
    int sockType = 0, typeLen = sizeof(sockType);

    if (!name) return g_origConnect(s, name, namelen);

    /* IPv6 is refused outright when the switch is on. The application then
       falls back to IPv4, which the rest of this hook can redirect. */
    if (name->sa_family == AF_INET6) {
        if (g_state && g_state->blockIPv6) {
            hooklog("[hook] connect: IPv6 blocked");
            WSASetLastError(WSAEAFNOSUPPORT);
            return SOCKET_ERROR;
        }
        return g_origConnect(s, name, namelen);
    }

    if (name->sa_family != AF_INET || namelen < (int)sizeof(struct sockaddr_in)) {
        return g_origConnect(s, name, namelen);
    }

    getsockopt(s, SOL_SOCKET, SO_TYPE, (char *)&sockType, &typeLen);

    const struct sockaddr_in *in = (const struct sockaddr_in *)name;
    int isLoopback = ((ntohl(in->sin_addr.s_addr) >> 24) == 127);
    USHORT port = ntohs(in->sin_port);

    /* UDP DNS: rewrite to the local synthesising resolver instead of letting
       the query reach the system resolver. This is what covers a pure-Go
       (`netgo`) resolver, which builds DNS packets itself over UDP. */
    if (sockType == SOCK_DGRAM && port == 53 && g_state && g_state->fakeDNS && g_state->dnsPort) {
        rewritten = *in;
        rewritten.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
        rewritten.sin_port = htons((USHORT)g_state->dnsPort);
        hooklog("[hook] connect: DNS -> local synthesizer 127.0.0.1:%ld", g_state->dnsPort);
        return g_origConnect(s, (const struct sockaddr *)&rewritten, sizeof(rewritten));
    }

    if (sockType == SOCK_DGRAM) {
        /* Datagrams are never proxied, so an unwanted one can only leak. With
         * the relay down there is nothing to redirect to and the block rules
         * are the only remaining protection, hence the refusal. */
        if (isLoopback) return g_origConnect(s, name, namelen);
        if (!g_state || !g_state->relayReady) {
            hooklog("[hook] connect: UDP with relay down, failing closed");
            WSASetLastError(WSAECONNREFUSED);
            return SOCKET_ERROR;
        }
        if (g_state->blockUDP) {
            hooklog("[hook] connect: UDP to %u.%u.%u.%u:%u blocked",
                (ntohl(in->sin_addr.s_addr) >> 24) & 0xFF, (ntohl(in->sin_addr.s_addr) >> 16) & 0xFF,
                (ntohl(in->sin_addr.s_addr) >> 8) & 0xFF, ntohl(in->sin_addr.s_addr) & 0xFF, port);
            WSASetLastError(WSAECONNREFUSED);
            return SOCKET_ERROR;
        }
        return g_origConnect(s, name, namelen);
    }

    /* Loopback stays untouched: the relay and local services must work. Every
     * other TCP destination is proxied or refused - there is deliberately no
     * path here that connects to the caller's address. */
    if (isLoopback) return g_origConnect(s, name, namelen);
    if (!g_state || !g_state->relayReady) {
        hooklog("[hook] connect: relay not ready, failing closed");
        WSASetLastError(WSAECONNREFUSED);
        return SOCKET_ERROR;
    }
    if (!ensureLocalPort(s, &localPort) || !registerMapping(localPort, name, NULL)) {
        hooklog("[hook] connect: no mapping slot, failing closed");
        WSASetLastError(WSAECONNREFUSED);
        return SOCKET_ERROR;
    }

    rewritten = *in;
    rewritten.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
    rewritten.sin_port = htons(g_state->relayPort);
    hooklog("[hook] connect   s=%llu localPort=%u -> 127.0.0.1:%u",
         (unsigned long long)s, localPort, g_state->relayPort);
    return g_origConnect(s, (const struct sockaddr *)&rewritten, sizeof(rewritten));
}

/* Connectionless UDP: a caller may use sendto without connect. DNS still gets
   redirected to the local synthesizer; every other non-loopback UDP datagram
   is refused when UDP blocking is on. */
static int WSAAPI HookedSendTo(
    SOCKET s, const char FAR *buf, int len, int flags,
    const struct sockaddr FAR *to, int tolen)
{
    if (to && to->sa_family == AF_INET && tolen >= (int)sizeof(struct sockaddr_in)) {
        const struct sockaddr_in *in = (const struct sockaddr_in *)to;
        int isLoopback = ((ntohl(in->sin_addr.s_addr) >> 24) == 127);
        USHORT port = ntohs(in->sin_port);
        if (!isLoopback) {
            if (port == 53 && g_state && g_state->fakeDNS && g_state->dnsPort) {
                struct sockaddr_in dst = *in;
                dst.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
                dst.sin_port = htons((USHORT)g_state->dnsPort);
                return g_origSendTo(s, buf, len, flags, (const struct sockaddr *)&dst, sizeof(dst));
            }
            /* With the relay down there is no redirection left and the block
             * rules are the only protection, so the datagram is refused rather
             * than sent. */
            if (!g_state || !g_state->relayReady || g_state->blockUDP) {
                hooklog("[hook] sendto: UDP blocked to port %u (relay ready=%ld)",
                        port, g_state ? g_state->relayReady : -1L);
                WSASetLastError(WSAECONNREFUSED);
                return SOCKET_ERROR;
            }
        }
    } else if (to && to->sa_family == AF_INET6 && g_state && g_state->blockIPv6) {
        hooklog("[hook] sendto: IPv6 blocked");
        WSASetLastError(WSAEAFNOSUPPORT);
        return SOCKET_ERROR;
    }
    return g_origSendTo(s, buf, len, flags, to, tolen);
}

static int WSAAPI HookedWSASendTo(
    SOCKET s, LPWSABUF lpBuffers, DWORD dwBufferCount,
    LPDWORD lpNumberOfBytesSent, DWORD dwFlags,
    const struct sockaddr FAR *lpTo, int iToLen,
    LPWSAOVERLAPPED lpOverlapped,
    LPWSAOVERLAPPED_COMPLETION_ROUTINE lpCompletionRoutine)
{
    if (lpTo && lpTo->sa_family == AF_INET && iToLen >= (int)sizeof(struct sockaddr_in)) {
        const struct sockaddr_in *in = (const struct sockaddr_in *)lpTo;
        int isLoopback = ((ntohl(in->sin_addr.s_addr) >> 24) == 127);
        USHORT port = ntohs(in->sin_port);
        if (!isLoopback) {
            if (port == 53 && g_state && g_state->fakeDNS && g_state->dnsPort) {
                struct sockaddr_in dst = *in;
                dst.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
                dst.sin_port = htons((USHORT)g_state->dnsPort);
                return g_origWSASendTo(s, lpBuffers, dwBufferCount, lpNumberOfBytesSent,
                                       dwFlags, (const struct sockaddr *)&dst, sizeof(dst),
                                       lpOverlapped, lpCompletionRoutine);
            }
            /* Same fail-closed rule as sendto: no relay, no datagram. */
            if (!g_state || !g_state->relayReady || g_state->blockUDP) {
                hooklog("[hook] WSASendTo: UDP blocked to port %u (relay ready=%ld)",
                        port, g_state ? g_state->relayReady : -1L);
                WSASetLastError(WSAECONNREFUSED);
                return SOCKET_ERROR;
            }
        }
    } else if (lpTo && lpTo->sa_family == AF_INET6 && g_state && g_state->blockIPv6) {
        hooklog("[hook] WSASendTo: IPv6 blocked");
        WSASetLastError(WSAEAFNOSUPPORT);
        return SOCKET_ERROR;
    }
    return g_origWSASendTo(s, lpBuffers, dwBufferCount, lpNumberOfBytesSent,
                           dwFlags, lpTo, iToLen, lpOverlapped, lpCompletionRoutine);
}

/* Declared ahead of the DnsQuery hooks, which use it to decide whether a name
 * is a literal and therefore must bypass the Fake-IP path. */
static BOOL isIpLiteral(const char *host);

/* dnsapi!DnsQuery_W is a separate path from GetAddrInfoW: it hands back a
   DNS_RECORDW list rather than addrinfo. Chromium and some system components
   use it, so it needs its own handling.

   The original resolver is never called for a normal hostname. Calling it and
   rewriting the answer afterwards would still have put a real query on the
   wire, which is precisely the leak this is meant to stop. The record list is
   therefore synthesised here.

   A synthesised list cannot be freed by the caller's usual DnsRecordListFree
   path, because those buffers are not on the system DNS heap. The pointers are
   registered in g_ownRecs and DnsRecordListFree is hooked to release them with
   HeapFree instead. Anything not in that array goes to the real function, so
   lists produced by the system keep working.

   Earlier versions also had a real accounting bug: a 64-bit HMODULE read back
   through the 32-bit GetExitCodeThread made successful injections look like
   failures. That is fixed in injectIntoChild; see the note there. */

#define FAKE_REC_MAX 64

typedef VOID (WINAPI *PFN_DnsRecordListFree)(PVOID pData, DNS_FREE_TYPE FreeType);

static PDNS_RECORDW g_ownRecs[FAKE_REC_MAX];
static PFN_DnsRecordListFree g_origDnsRecordListFree = NULL;

/* Registers a synthesised record list so its free can be recognised. */
static BOOL ownRecord(PDNS_RECORDW rec) {
    BOOL ok = FALSE;
    EnterCriticalSection(&g_lock);
    for (int i = 0; i < FAKE_REC_MAX; i++) {
        if (!g_ownRecs[i]) { g_ownRecs[i] = rec; ok = TRUE; break; }
    }
    LeaveCriticalSection(&g_lock);
    return ok;
}

/* Returns TRUE when the pointer belongs to a synthesised list. */
static BOOL disownRecord(PVOID p) {
    BOOL found = FALSE;
    EnterCriticalSection(&g_lock);
    for (int i = 0; i < FAKE_REC_MAX; i++) {
        if (g_ownRecs[i] == (PDNS_RECORDW)p) { g_ownRecs[i] = NULL; found = TRUE; break; }
    }
    LeaveCriticalSection(&g_lock);
    return found;
}

/* Builds a one-record A answer for name -> fake.
 *
 * pName is a separate heap copy: the caller frees the record, and a pointer
 * into the caller's own argument string would be freed twice. */
static PDNS_RECORDW buildFakeRecord(PCWSTR name, ULONG fake) {
    size_t chars = 0;
    WCHAR *nameCopy;
    PDNS_RECORDW rec;

    if (!g_origDnsRecordListFree) return NULL;
    while (name[chars]) chars++;
    chars++;

    rec = (PDNS_RECORDW)HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, sizeof(DNS_RECORDW));
    if (!rec) return NULL;
    nameCopy = (WCHAR *)HeapAlloc(GetProcessHeap(), 0, chars * sizeof(WCHAR));
    if (!nameCopy) {
        HeapFree(GetProcessHeap(), 0, rec);
        return NULL;
    }
    memcpy(nameCopy, name, chars * sizeof(WCHAR));

    rec->pNext       = NULL;
    rec->pName       = nameCopy;
    rec->wType       = DNS_TYPE_A;
    rec->wDataLength = sizeof(DNS_A_DATA);
    rec->Flags.DW    = 0;
    rec->dwTtl       = 60;
    rec->dwReserved  = 0;
    rec->Data.A.IpAddress = fake;

    if (!ownRecord(rec)) {
        /* Registry full: the caller would free this through a path that cannot
         * recognise it, so fail instead of returning an unowned pointer. */
        HeapFree(GetProcessHeap(), 0, nameCopy);
        HeapFree(GetProcessHeap(), 0, rec);
        return NULL;
    }
    return rec;
}

static BOOL wideToUtf8(PCWSTR w, char *out, int outLen) {
    if (!w) return FALSE;
    int n = WideCharToMultiByte(CP_UTF8, 0, w, -1, out, outLen - 1, NULL, NULL);
    if (n <= 0) return FALSE;
    out[outLen - 1] = '\0';
    return TRUE;
}

static DNS_STATUS WINAPI HookedDnsQueryA(
    PCSTR name, WORD type, DWORD options, PVOID extra,
    PDNS_RECORDA *results, PVOID *reserved)
{
    if (!name || !results) return g_origDnsQueryA(name, type, options, extra, results, reserved);
    *results = NULL;
    if (!g_origDnsRecordListFree || !g_state || !g_state->fakeDNS || type != DNS_TYPE_A || !name[0] || isIpLiteral(name)) return DNS_INFO_NO_RECORDS;
    size_t len = 0;
    for (; name[len]; len++) {
        if (len >= 255 || (unsigned char)name[len] >= 128) return DNS_INFO_NO_RECORDS;
    }
    ULONG fake = fakeForHost(name);
    if (!fake) return DNS_INFO_NO_RECORDS;
    PDNS_RECORDA rec = (PDNS_RECORDA)HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, sizeof(DNS_RECORDA));
    if (!rec) return DNS_INFO_NO_RECORDS;
    char *copy = (char *)HeapAlloc(GetProcessHeap(), 0, len + 1);
    if (!copy) { HeapFree(GetProcessHeap(), 0, rec); return DNS_INFO_NO_RECORDS; }
    memcpy(copy, name, len + 1);
    rec->pName = copy;
    rec->wType = DNS_TYPE_A;
    rec->wDataLength = sizeof(DNS_A_DATA);
    rec->Flags.S.CharSet = DnsCharSetAnsi;
    rec->dwTtl = 60;
    rec->Data.A.IpAddress = fake;
    if (!ownRecord((PDNS_RECORDW)rec)) { HeapFree(GetProcessHeap(), 0, copy); HeapFree(GetProcessHeap(), 0, rec); return DNS_INFO_NO_RECORDS; }
    *results = rec;
    hooklog("[hook] DnsQuery_A fake-record path");
    return ERROR_SUCCESS;
}

static DNS_STATUS WINAPI HookedDnsQueryUTF8(
    PCSTR name, WORD type, DWORD options, PVOID extra,
    PDNS_RECORDA *results, PVOID *reserved)
{
    if (!name || !results) return g_origDnsQueryUTF8(name, type, options, extra, results, reserved);
    DNS_STATUS status = HookedDnsQueryA(name, type, options, extra, results, reserved);
    if (status == ERROR_SUCCESS && *results) (*results)->Flags.S.CharSet = DnsCharSetUtf8;
    return status;
}

static DNS_STATUS WINAPI HookedDnsQueryW(
    PCWSTR pszName, WORD wType, DWORD Options,
    PVOID pExtra, PDNS_RECORDW *ppQueryResultsSet, PVOID *pReserved)
{
    char host[256];
    ULONG fake;

    if (!pszName || !ppQueryResultsSet) {
        return g_origDnsQueryW(pszName, wType, Options, pExtra, ppQueryResultsSet, pReserved);
    }
    *ppQueryResultsSet = NULL;
    if (!g_state || !g_state->fakeDNS || !wideToUtf8(pszName, host, sizeof(host)) || host[0] == '\0' || isIpLiteral(host)) {
        return DNS_INFO_NO_RECORDS;
    }

    /* AAAA is refused rather than resolved when IPv6 is blocked, so the client
     * cannot pick a family the connect hook would only reject later. */
    if (wType == DNS_TYPE_AAAA) {
        if (g_state->blockIPv6) {
            hooklog("[hook] DnsQuery_W %s AAAA suppressed", host);
            return DNS_INFO_NO_RECORDS;
        }
        return DNS_INFO_NO_RECORDS;
    }

    /* Every other type is refused instead of leaked. There is no way to
     * synthesise MX/TXT/SRV answers here, and forwarding the query would put a
     * real lookup on the wire. A "no records" answer keeps the application
     * bounded and leaks nothing. */
    if (wType != DNS_TYPE_A) {
        hooklog("[hook] DnsQuery_W %s type=%u refused (no local synthesis)", host, wType);
        return DNS_INFO_NO_RECORDS;
    }

    fake = fakeForHost(host);
    if (fake == 0) {
        hooklog("[hook] DnsQuery_W %s: fake table unusable, refusing", host);
        return DNS_INFO_NO_RECORDS;
    }

    PDNS_RECORDW rec = buildFakeRecord(pszName, fake);
    if (!rec) {
        hooklog("[hook] DnsQuery_W %s: allocation failed, refusing", host);
        return DNS_INFO_NO_RECORDS;
    }
    *ppQueryResultsSet = rec;
    hooklog("[hook] DnsQuery_W %s A -> fake %u.%u.%u.%u", host,
        (ntohl(fake) >> 24) & 0xFF, (ntohl(fake) >> 16) & 0xFF,
        (ntohl(fake) >> 8) & 0xFF, ntohl(fake) & 0xFF);
    return ERROR_SUCCESS;
}

static DNS_STATUS WINAPI HookedDnsQueryEx(
    PDNS_QUERY_REQUEST_LOCAL pQueryRequest,
    PDNS_QUERY_RESULT pQueryResults,
    PVOID pCancelHandle)
{
    char host[256];
    ULONG fake;

    if (!pQueryRequest || !pQueryResults) {
        return g_origDnsQueryEx(pQueryRequest, pQueryResults, pCancelHandle);
    }

    if (!g_state || !g_state->fakeDNS) {
        pQueryResults->pQueryRecords = NULL;
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        return DNS_INFO_NO_RECORDS;
    }

    /* The asynchronous form delivers records through a completion callback this
     * hook cannot intercept, so it cannot be synthesised safely. Refusing is the
     * only option that does not leak a real lookup. */
    if (pQueryRequest->pQueryCompletionCallback) {
        hooklog("[hook] DnsQueryEx async refused");
        return DNS_ERROR_RCODE_REFUSED;
    }

    if (!wideToUtf8(pQueryRequest->QueryName, host, sizeof(host)) || host[0] == '\0' ||
        isIpLiteral(host)) {
        pQueryResults->pQueryRecords = NULL;
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        return DNS_INFO_NO_RECORDS;
    }

    pQueryResults->pQueryRecords = NULL;

    if (pQueryRequest->QueryType == DNS_TYPE_AAAA && g_state->blockIPv6) {
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        hooklog("[hook] DnsQueryEx %s AAAA suppressed", host);
        return DNS_INFO_NO_RECORDS;
    }
    if (pQueryRequest->QueryType != DNS_TYPE_A) {
        hooklog("[hook] DnsQueryEx %s type=%u refused", host, pQueryRequest->QueryType);
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        return DNS_INFO_NO_RECORDS;
    }

    fake = fakeForHost(host);
    if (fake == 0) {
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        return DNS_INFO_NO_RECORDS;
    }
    PDNS_RECORDW rec = buildFakeRecord(pQueryRequest->QueryName, fake);
    if (!rec) {
        pQueryResults->QueryStatus = DNS_INFO_NO_RECORDS;
        return DNS_INFO_NO_RECORDS;
    }

    pQueryResults->QueryStatus = ERROR_SUCCESS;
    pQueryResults->pQueryRecords = (PDNS_RECORD)rec;
    hooklog("[hook] DnsQueryEx %s A -> fake", host);
    return ERROR_SUCCESS;
}

/* Frees a synthesised list, or defers to the system for anything else. */
static VOID WINAPI HookedDnsRecordListFree(PVOID pData, DNS_FREE_TYPE FreeType) {
    if (pData && disownRecord(pData)) {
        PDNS_RECORDW rec = (PDNS_RECORDW)pData;
        while (rec) {
            PDNS_RECORDW next = rec->pNext;
            if (rec->pName) HeapFree(GetProcessHeap(), 0, rec->pName);
            HeapFree(GetProcessHeap(), 0, rec);
            rec = next;
        }
        return;
    }
    if (g_origDnsRecordListFree) g_origDnsRecordListFree(pData, FreeType);
}

/* Returns TRUE when the name is an IPv4/IPv6 literal rather than a host name.
 *
 * A literal must bypass the Fake-IP path entirely: there is no hostname to map
 * and the relay can dial the address directly, so rewriting it would only make
 * the CONNECT carry a bogus domain. */
static BOOL isIpLiteral(const char *host) {
    if (strchr(host, ':')) return TRUE;              /* IPv6 */
    if (inet_addr(host) != INADDR_NONE) return TRUE; /* dotted IPv4 */
    return FALSE;
}

static INT WSAAPI HookedGetAddrInfoW(
    PCWSTR pNodeName, PCWSTR pServiceName,
    const ADDRINFOW *pHints, PADDRINFOW *ppResult)
{
    char host[256] = {0};
    WCHAR fakeWide[32];
    struct in_addr numeric4;
    struct in6_addr numeric6;

    if (!pNodeName) {
        return g_origGetAddrInfoW(pNodeName, pServiceName, pHints, ppResult);
    }

    if (!WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, pNodeName, -1, host, sizeof(host), NULL, NULL) || host[0] == '\0') {
        if (ppResult) *ppResult = NULL;
        return WSAHOST_NOT_FOUND;
    }
    if (InetPtonW(AF_INET, pNodeName, &numeric4) == 1 || InetPtonW(AF_INET6, pNodeName, &numeric6) == 1) {
        return g_origGetAddrInfoW(pNodeName, pServiceName, pHints, ppResult);
    }
    if (!g_state || !g_state->fakeDNS) {
        if (ppResult) *ppResult = NULL;
        return WSAHOST_NOT_FOUND;
    }

    /* Resolve locally and return the fake address as a numeric literal.
     *
     * The original resolver is deliberately NOT called first. Its whole job is
     * to ask a real DNS server, which is exactly the leak this hook exists to
     * prevent: by the time the answer came back the query had already left the
     * machine. Asking it for the synthesised literal instead keeps the call
     * local, and because the system allocates the result the caller's
     * FreeAddrInfoW stays valid. */
    ULONG fake = fakeForHost(host);
    if (fake == 0) {
        hooklog("[hook] GetAddrInfoW %s: fake table unusable, refusing", host);
        if (ppResult) *ppResult = NULL;
        return WSAHOST_NOT_FOUND;
    }

    _snwprintf(fakeWide, sizeof(fakeWide) / sizeof(fakeWide[0]), L"%u.%u.%u.%u",
               (unsigned)((ntohl(fake) >> 24) & 0xFF), (unsigned)((ntohl(fake) >> 16) & 0xFF),
               (unsigned)((ntohl(fake) >> 8) & 0xFF), (unsigned)(ntohl(fake) & 0xFF));
    fakeWide[(sizeof(fakeWide) / sizeof(fakeWide[0])) - 1] = L'\0';

    ADDRINFOW hints;
    if (pHints) {
        hints = *pHints;
    } else {
        memset(&hints, 0, sizeof(hints));
    }
    hints.ai_flags |= AI_NUMERICHOST;
    /* A fake address only exists as IPv4, so a caller asking for AF_UNSPEC (or
     * for AAAA, which cannot be honoured) is pinned to IPv4. Returning AAAA
     * here would produce an address the hook then has to refuse. */
    if (hints.ai_family == AF_UNSPEC || hints.ai_family == AF_INET6) {
        hints.ai_family = AF_INET;
    }
    if (hints.ai_family != AF_INET) {
        hooklog("[hook] GetAddrInfoW %s: unsupported family %d", host, hints.ai_family);
        if (ppResult) *ppResult = NULL;
        return WSAHOST_NOT_FOUND;
    }

    hooklog("[hook] GetAddrInfoW %s -> fake %ls", host, fakeWide);
    return g_origGetAddrInfoW(fakeWide, pServiceName, &hints, ppResult);
}

/* Resolve a synthetic numeric address synchronously even when the caller
 * offers an OVERLAPPED. Immediate completion returns the result directly; the
 * caller handles it without a later callback. This is still only one resolver
 * entry point and does not establish complete DNS protection. */
static INT WSAAPI HookedGetAddrInfoExW(
    PCWSTR name, PCWSTR service, DWORD nameSpace, LPGUID nspId,
    const ADDRINFOEXW *pHints, PADDRINFOEXW *result, PTIMEVAL timeout,
    LPOVERLAPPED overlapped, LPLOOKUPSERVICE_COMPLETION_ROUTINE completion,
    LPHANDLE nameHandle)
{
    char host[256] = {0};
    WCHAR fakeWide[32];
    struct in_addr ip4;
    struct in6_addr ip6;
    if (!name || InetPtonW(AF_INET, name, &ip4) == 1 || InetPtonW(AF_INET6, name, &ip6) == 1)
        return g_origGetAddrInfoExW(name, service, nameSpace, nspId, pHints, result, timeout, overlapped, completion, nameHandle);
    if (result) *result = NULL;
    if (nameHandle) *nameHandle = NULL;
    if (!g_state || !g_state->fakeDNS ||
        WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, name, -1, host, sizeof(host), NULL, NULL) == 0) {
        WSASetLastError(WSAHOST_NOT_FOUND);
        return WSAHOST_NOT_FOUND;
    }
    ULONG fake = fakeForHost(host);
    if (!fake) { WSASetLastError(WSAHOST_NOT_FOUND); return WSAHOST_NOT_FOUND; }
    _snwprintf(fakeWide, sizeof(fakeWide)/sizeof(fakeWide[0]), L"%u.%u.%u.%u",
        (unsigned)((ntohl(fake)>>24)&0xFF), (unsigned)((ntohl(fake)>>16)&0xFF),
        (unsigned)((ntohl(fake)>>8)&0xFF), (unsigned)(ntohl(fake)&0xFF));
    fakeWide[(sizeof(fakeWide)/sizeof(fakeWide[0]))-1] = L'\0';
    ADDRINFOEXW hints;
    if (pHints) hints = *pHints; else memset(&hints, 0, sizeof(hints));
    hints.ai_flags |= AI_NUMERICHOST;
    if (hints.ai_family == AF_UNSPEC) hints.ai_family = AF_INET;
    if (hints.ai_family != AF_INET) { WSASetLastError(WSAHOST_NOT_FOUND); return WSAHOST_NOT_FOUND; }
    INT rc = g_origGetAddrInfoExW(fakeWide, service, nameSpace, nspId, &hints, result, timeout, NULL, NULL, NULL);
    hooklog("[hook] GetAddrInfoExW immediate fake-address path (overlapped=%d result=%d)", overlapped != NULL, rc);
    return rc;
}

/* Returns TRUE when the DLL is confirmed loaded in the child.
   A 32-bit child cannot load this 64-bit DLL, so it is reported as a failure
   and the caller must terminate it rather than let it run unprotected. */
/* Confirms the hook DLL is loaded in a process by enumerating its modules.
 *
 * The obvious check is GetExitCodeThread on the remote LoadLibraryA call, but
 * that returns a DWORD while a 64-bit HMODULE is a 64-bit address: a legitimate
 * load whose handle happens to be above 4GB truncates to 0 and reads as a
 * failure, and a thread that is still running reads back STILL_ACTIVE (259),
 * which also reads as success. Enumerating modules answers the actual question
 * and matches how internal/launcher verifies its own injections. */
static BOOL moduleLoadedInProcess(DWORD pid, const char *dllName) {
    HANDLE snap = CreateToolhelp32Snapshot(TH32CS_SNAPMODULE | TH32CS_SNAPMODULE32, pid);
    MODULEENTRY32 me;
    BOOL found = FALSE;

    if (snap == INVALID_HANDLE_VALUE) return FALSE;
    me.dwSize = sizeof(me);
    if (Module32First(snap, &me)) {
        do {
            if (_stricmp(me.szModule, dllName) == 0) { found = TRUE; break; }
        } while (Module32Next(snap, &me));
    }
    CloseHandle(snap);
    return found;
}

static BOOL loadChildModule(HANDLE hProcess, DWORD pid, const WCHAR *dllPath, const char *base) {
    SIZE_T len = (wcslen(dllPath) + 1) * sizeof(WCHAR);
    LPVOID remote = VirtualAllocEx(hProcess, NULL, len, MEM_COMMIT | MEM_RESERVE, PAGE_READWRITE);
    if (!remote) {
        hooklog("[hook] inject: VirtualAllocEx failed pid=%lu err=%lu", pid, GetLastError());
        return FALSE;
    }
    if (!WriteProcessMemory(hProcess, remote, dllPath, len, NULL)) {
        hooklog("[hook] inject: WriteProcessMemory failed pid=%lu err=%lu", pid, GetLastError());
        VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        return FALSE;
    }
    HMODULE k32 = GetModuleHandleA("kernel32.dll");
    LPTHREAD_START_ROUTINE loader =
        (LPTHREAD_START_ROUTINE)GetProcAddress(k32, "LoadLibraryW");
    HANDLE hRemote = CreateRemoteThread(hProcess, NULL, 0, loader, remote, 0, NULL);
    if (!hRemote) {
        hooklog("[hook] inject: CreateRemoteThread failed pid=%lu err=%lu", pid, GetLastError());
        VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        return FALSE;
    }

    /* A timeout is a failure, not a success. The old code ignored the wait
     * result and then read the exit code, which for a still-running thread is
     * STILL_ACTIVE - so a child whose loader hung would have been declared
     * hooked and resumed unprotected. */
    DWORD wait = WaitForSingleObject(hRemote, 10000);
    CloseHandle(hRemote);
    if (wait != WAIT_OBJECT_0) {
        /* The remote thread may still read its argument. Terminate only this
         * newly created suspended child before releasing that memory. */
        TerminateProcess(hProcess, 1);
        if (WaitForSingleObject(hProcess, 5000) == WAIT_OBJECT_0)
            VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        hooklog("[hook] inject: LoadLibraryW wait=%lu in pid=%lu; refusing", wait, pid);
        return FALSE;
    }
    VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);

    if (!moduleLoadedInProcess(pid, base)) {
        hooklog("[hook] inject: %s not present in pid=%lu after load; refusing", base, pid);
        return FALSE;
    }
    hooklog("[hook] inject: verified %s in child pid=%lu", base, pid);
    return TRUE;
}

static BOOL injectIntoChild(HANDLE hProcess, DWORD pid) {
    HMODULE self = g_self;
    if (!self) return FALSE;
    typedef BOOL (WINAPI *PFN_IsWow64Process2)(HANDLE, USHORT *, USHORT *);
    PFN_IsWow64Process2 isWow64Process2 =
        (PFN_IsWow64Process2)GetProcAddress(GetModuleHandleA("kernel32.dll"), "IsWow64Process2");
    if (isWow64Process2) {
        USHORT processMachine = 0, nativeMachine = 0;
        if (isWow64Process2(hProcess, &processMachine, &nativeMachine) && processMachine == IMAGE_FILE_MACHINE_I386) return FALSE;
    }
    WCHAR dnsPath[MAX_PATH], dllPath[MAX_PATH];
    UINT n = GetSystemDirectoryW(dnsPath, MAX_PATH);
    if (!n || n >= MAX_PATH - 12) return FALSE;
    wcscat(dnsPath, L"\\dnsapi.dll");
    if (!loadChildModule(hProcess, pid, dnsPath, "dnsapi.dll")) return FALSE;
    n = GetModuleFileNameW(self, dllPath, MAX_PATH);
    if (!n || n >= MAX_PATH) return FALSE;
    const WCHAR *baseWide = wcsrchr(dllPath, L'\\');
    baseWide = baseWide ? baseWide + 1 : dllPath;
    char base[MAX_PATH];
    if (!WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, baseWide, -1, base, sizeof(base), NULL, NULL)) return FALSE;
    return loadChildModule(hProcess, pid, dllPath, base);
}

static BOOL WINAPI HookedCreateProcessW(
    LPCWSTR lpApplicationName, LPWSTR lpCommandLine,
    LPSECURITY_ATTRIBUTES lpProcessAttributes,
    LPSECURITY_ATTRIBUTES lpThreadAttributes,
    BOOL bInheritHandles, DWORD dwCreationFlags,
    LPVOID lpEnvironment, LPCWSTR lpCurrentDirectory,
    LPSTARTUPINFOW lpStartupInfo, LPPROCESS_INFORMATION lpProcessInformation)
{
    /* Always create suspended so the child cannot run before the DLL is in. */
    DWORD flags = dwCreationFlags | CREATE_SUSPENDED;
    BOOL ok = g_origCreateProcessW(lpApplicationName, lpCommandLine,
                                   lpProcessAttributes, lpThreadAttributes,
                                   bInheritHandles, flags, lpEnvironment,
                                   lpCurrentDirectory, lpStartupInfo,
                                   lpProcessInformation);
    if (!ok || !lpProcessInformation) return ok;

    hooklog("[hook] CreateProcessW child pid=%lu", lpProcessInformation->dwProcessId);

    /* fail-closed: a child that cannot be hooked must not run at all. */
    if (!injectIntoChild(lpProcessInformation->hProcess, lpProcessInformation->dwProcessId)) {
        hooklog("[hook] CreateProcessW: injection failed, terminating pid=%lu",
                lpProcessInformation->dwProcessId);
        TerminateProcess(lpProcessInformation->hProcess, 1);
        CloseHandle(lpProcessInformation->hThread);
        CloseHandle(lpProcessInformation->hProcess);
        lpProcessInformation->hProcess = NULL;
        lpProcessInformation->hThread = NULL;
        SetLastError(ERROR_ACCESS_DENIED);
        return FALSE;
    }

    if (!(dwCreationFlags & CREATE_SUSPENDED)) {
        ResumeThread(lpProcessInformation->hThread);
    }
    return ok;
}

/* ---------- install / uninstall ---------- */

/* Installs every hook that can be installed, then enables them together.
 *
 * Ordering and failure policy matter here. CreateProcessW goes first and never
 * aborts the sequence: child-process inheritance is the one hook that keeps a
 * spawned process from running unhooked, so it must not be skipped because an
 * unrelated module happened to be unavailable. Each later hook is independent,
 * and a missing one is logged rather than treated as fatal - a process with
 * only some hooks is weaker but still bounded by the guard rules.
 *
 * No LoadLibrary here. This runs from DllMain under the loader lock, and
 * LoadLibrary takes the same lock, so it would deadlock the process. ws2_32 is
 * a static import of this DLL and therefore already loaded; dnsapi is only
 * hooked when it is already resident. */
static BOOL installHooks(void) {
    MH_STATUS st;
    int installed = 0;

    st = MH_Initialize();
    if (st != MH_OK && st != MH_ERROR_ALREADY_INITIALIZED) {
        hooklog("[hook] MH_Initialize failed: %s", MH_StatusToString(st));
        return FALSE;
    }

    /* Child-process inheritance first, and eager. */
    HMODULE k32 = GetModuleHandleA("kernel32.dll");
    void *pCP = k32 ? (void *)GetProcAddress(k32, "CreateProcessW") : NULL;
    if (pCP) {
        st = MH_CreateHook(pCP, (LPVOID)&HookedCreateProcessW, (LPVOID *)&g_origCreateProcessW);
        hooklog("[hook] MH_CreateHook CreateProcessW: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    } else {
        hooklog("[hook] CreateProcessW not found; child inheritance unavailable");
    }

    HMODULE ws2 = GetModuleHandleA("ws2_32.dll");
    if (!ws2) {
        hooklog("[hook] ws2_32 not loaded; refusing incomplete protection");
        return FALSE;
    }

    /* ConnectEx is NOT a DLL export. Intercept WSAIoctl and swap the pointer
       returned by SIO_GET_EXTENSION_FUNCTION_POINTER instead. */
    void *pIoctl = (void *)GetProcAddress(ws2, "WSAIoctl");
    if (pIoctl) {
        st = MH_CreateHook(pIoctl, (LPVOID)&HookedWSAIoctl, (LPVOID *)&g_origWSAIoctl);
        hooklog("[hook] MH_CreateHook WSAIoctl: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    } else {
        hooklog("[hook] WSAIoctl not found in ws2_32");
    }

    void *pConnect = (void *)GetProcAddress(ws2, "connect");
    if (pConnect) {
        st = MH_CreateHook(pConnect, (LPVOID)&HookedConnect, (LPVOID *)&g_origConnect);
        hooklog("[hook] MH_CreateHook connect: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    }

    void *pGAI = (void *)GetProcAddress(ws2, "GetAddrInfoW");
    if (pGAI) {
        st = MH_CreateHook(pGAI, (LPVOID)&HookedGetAddrInfoW, (LPVOID *)&g_origGetAddrInfoW);
        hooklog("[hook] MH_CreateHook GetAddrInfoW: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    }

    void *pGAIEx = (void *)GetProcAddress(ws2, "GetAddrInfoExW");
    if (pGAIEx) {
        st = MH_CreateHook(pGAIEx, (LPVOID)&HookedGetAddrInfoExW, (LPVOID *)&g_origGetAddrInfoExW);
        hooklog("[hook] MH_CreateHook GetAddrInfoExW: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    }

    void *pSendTo = (void *)GetProcAddress(ws2, "sendto");
    if (pSendTo) {
        st = MH_CreateHook(pSendTo, (LPVOID)&HookedSendTo, (LPVOID *)&g_origSendTo);
        hooklog("[hook] MH_CreateHook sendto: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    }

    void *pWSASendTo = (void *)GetProcAddress(ws2, "WSASendTo");
    if (pWSASendTo) {
        st = MH_CreateHook(pWSASendTo, (LPVOID)&HookedWSASendTo, (LPVOID *)&g_origWSASendTo);
        hooklog("[hook] MH_CreateHook WSASendTo: %s", MH_StatusToString(st));
        if (st == MH_OK) installed++;
    }

    /* This only covers dnsapi when it is already resident. A later load can
     * call these APIs without interception. Skipping is an unprotected gap,
     * not evidence that the application will never take these paths. */
    HMODULE dnsapi = GetModuleHandleA("dnsapi.dll");
    if (dnsapi) {
		void *pDQU = (void *)GetProcAddress(dnsapi, "DnsQuery_UTF8");
		if (pDQU) {
			st = MH_CreateHook(pDQU, (LPVOID)&HookedDnsQueryUTF8, (LPVOID *)&g_origDnsQueryUTF8);
			hooklog("[hook] MH_CreateHook DnsQuery_UTF8: %s", MH_StatusToString(st));
			if (st == MH_OK) installed++;
		}
		void *pDQA = (void *)GetProcAddress(dnsapi, "DnsQuery_A");
		if (pDQA) {
			st = MH_CreateHook(pDQA, (LPVOID)&HookedDnsQueryA, (LPVOID *)&g_origDnsQueryA);
			hooklog("[hook] MH_CreateHook DnsQuery_A: %s", MH_StatusToString(st));
			if (st == MH_OK) installed++;
		}
        void *pDQW = (void *)GetProcAddress(dnsapi, "DnsQuery_W");
        if (pDQW) {
            st = MH_CreateHook(pDQW, (LPVOID)&HookedDnsQueryW, (LPVOID *)&g_origDnsQueryW);
            hooklog("[hook] MH_CreateHook DnsQuery_W: %s", MH_StatusToString(st));
            if (st == MH_OK) installed++;
        }
        void *pDQE = (void *)GetProcAddress(dnsapi, "DnsQueryEx");
        if (pDQE) {
            st = MH_CreateHook(pDQE, (LPVOID)&HookedDnsQueryEx, (LPVOID *)&g_origDnsQueryEx);
            hooklog("[hook] MH_CreateHook DnsQueryEx: %s", MH_StatusToString(st));
            if (st == MH_OK) installed++;
        }
        /* Required for the synthesised lists: they must be freed by this
         * process's heap, not by the system DNS allocator. */
        void *pFree = (void *)GetProcAddress(dnsapi, "DnsRecordListFree");
        if (pFree) {
            st = MH_CreateHook(pFree, (LPVOID)&HookedDnsRecordListFree,
                               (LPVOID *)&g_origDnsRecordListFree);
            hooklog("[hook] MH_CreateHook DnsRecordListFree: %s", MH_StatusToString(st));
            if (st == MH_OK) installed++;
        } else {
            hooklog("[hook] DnsRecordListFree not found; DnsQuery hooks stay off");
        }
    } else {
        hooklog("[hook] dnsapi.dll not resident, DnsQuery hooks skipped");
    }

    st = MH_EnableHook(MH_ALL_HOOKS);
    hooklog("[hook] MH_EnableHook: %s (installed=%d)", MH_StatusToString(st), installed);
    /* Twelve named hooks are required by this experimental path. This still
     * does not cover every Windows resolver or child creation mechanism. */
    return st == MH_OK && installed == 12;
}

static void uninstallHooks(void) {
    MH_DisableHook(MH_ALL_HOOKS);
    MH_Uninitialize();
}

/* ---------- entry point ---------- */

BOOL WINAPI DllMain(HINSTANCE hinst, DWORD reason, LPVOID reserved) {
    (void)reserved;
    switch (reason) {
    case DLL_PROCESS_ATTACH: {
        g_self = (HMODULE)hinst;
        DisableThreadLibraryCalls(hinst);
        InitializeCriticalSection(&g_lock);
        g_lockReady = TRUE;

        g_map = OpenFileMappingW(FILE_MAP_ALL_ACCESS, FALSE, MAP_NAME);
        if (!g_map) g_map = CreateFileMappingW(INVALID_HANDLE_VALUE, NULL,
                                               PAGE_READWRITE,
                                               0, sizeof(SharedState), MAP_NAME);
        if (g_map) {
            g_state = (SharedState *)MapViewOfFile(g_map, FILE_MAP_ALL_ACCESS,
                                                   0, 0, sizeof(SharedState));
        }

        /* Open the same named mutex the relay creates, so writes to the shared
         * block are serialised across processes. CreateMutexW is idempotent:
         * whichever side runs first creates it and the other opens it. Name and
         * namespace must match relay.LockName exactly - a "Global\" prefix on
         * one side only would produce two distinct objects and exclude nothing.
         * Note this runs under the loader lock, but CreateMutexW is safe there;
         * it is LoadLibrary that is not. */
        g_mutex = CreateMutexW(NULL, FALSE, LOCK_NAME);
        if (!g_mutex) {
            hooklog("[hook] CreateMutexW failed err=%lu; shared state updates disabled",
                    GetLastError());
        }

        if (!g_state) {
            hooklog("[hook] shared mapping unavailable, hooks will pass through");
        } else {
            hooklog("[hook] attached pid=%lu relayPort=%u relayReady=%ld mutex=%p",
                 GetCurrentProcessId(), g_state->relayPort, g_state->relayReady,
                 (void *)g_mutex);
        }
        if (!g_state || !g_mutex || !installHooks()) {
            hooklog("[hook] initialization incomplete; refusing module load");
            uninstallHooks();
            if (g_state) UnmapViewOfFile(g_state);
            if (g_map) CloseHandle(g_map);
            if (g_mutex) CloseHandle(g_mutex);
            g_state = NULL; g_map = NULL; g_mutex = NULL;
            DeleteCriticalSection(&g_lock);
            g_lockReady = FALSE;
            return FALSE;
        }
        break;
    }
    case DLL_PROCESS_DETACH:
        if (!g_lockReady) break;
        uninstallHooks();
        if (g_state) UnmapViewOfFile(g_state);
        if (g_map) CloseHandle(g_map);
        if (g_mutex) CloseHandle(g_mutex);
        DeleteCriticalSection(&g_lock);
        g_lockReady = FALSE;
        break;
    }
    return TRUE;
}
