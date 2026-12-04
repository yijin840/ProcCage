// proccage_hook.dll - user-mode inline hook PoC for ProcCage.
//
// Hooks, using MinHook (inline / export-entry hooks, NOT IAT):
//   * ConnectEx      - the path Go's net.Dial actually uses on Windows
//   * connect        - the classic path, kept for coverage
//   * GetAddrInfoW   - DNS, so lookups never reach the system resolver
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
    LONG    ringPos;        /* shared ring eviction cursor */
    MapEntry entries[MAX_ENTRIES];
    FakeSlot fake[FAKE_SLOTS];
} SharedState;

static SharedState *g_state = NULL;
static HANDLE       g_map   = NULL;
static HMODULE      g_self  = NULL;
static CRITICAL_SECTION g_lock;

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

typedef DNS_STATUS (WINAPI *PFN_DnsQuery_W)(
    PCWSTR pszName, WORD wType, DWORD Options,
    PVOID pExtra, PDNS_RECORD *ppQueryResultsSet, PVOID *pReserved);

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
static PFN_CreateProcessW g_origCreateProcessW = NULL;
static PFN_WSAIoctl       g_origWSAIoctl      = NULL;
static PFN_sendto         g_origSendTo        = NULL;
static PFN_WSASendTo      g_origWSASendTo     = NULL;
static PFN_DnsQuery_W     g_origDnsQueryW     = NULL;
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

static int registerMapping(USHORT localPort, const struct sockaddr *name, const char *host) {
    if (!g_state || !g_state->relayReady) return 0;

    const struct sockaddr_in *in = (const struct sockaddr_in *)name;
    EnterCriticalSection(&g_lock);
    for (int i = 0; i < MAX_ENTRIES; i++) {
        MapEntry *e = &g_state->entries[i];
        if (e->inUse) continue;
        e->localPort = localPort;
        e->origPort  = ntohs(in->sin_port);
        e->origAddr  = in->sin_addr.s_addr;
        if (host) {
            strncpy(e->origHost, host, sizeof(e->origHost) - 1);
            e->origHost[sizeof(e->origHost) - 1] = '\0';
        } else {
            e->origHost[0] = '\0';
        }
        e->inUse = 1;
        InterlockedIncrement(&g_state->entryCount);
        LeaveCriticalSection(&g_lock);
        return 1;
    }
    LeaveCriticalSection(&g_lock);
    return 0;
}

/* Fake-IP pool: 198.18.0.0/15 is reserved for benchmarking and never
   routable, so a fake address can never collide with a real destination.
   The table is fixed-size with ring eviction: a long-running process cannot
   grow it, and the oldest entry is overwritten when it is full.

   Allocation is coordinated through the shared block rather than per-process
   state: the hook and the relay would otherwise hand out different fake
   addresses for the same hostname and corrupt the mapping. The lookup is a
   plain linear scan over 4096 slots; DNS is infrequent enough that this is
   cheaper than keeping a second hash index consistent across processes. */
static ULONG fakeForHost(const char *host) {
    ULONG fake = 0;

    EnterCriticalSection(&g_lock);

    if (!g_state) {
        LeaveCriticalSection(&g_lock);
        return 0;
    }

    for (int i = 0; i < FAKE_SLOTS; i++) {
        FakeSlot *s = &g_state->fake[i];
        if (s->inUse && strcmp(s->host, host) == 0) {
            fake = s->fake;
            LeaveCriticalSection(&g_lock);
            return fake;
        }
    }

    /* Not present: take a slot in ring order. */
    int idx = (int)(g_state->ringPos % FAKE_SLOTS);
    g_state->ringPos++;

    LONG n = ++g_state->fakeSeq;
    LONG r = n % 131072;          /* 198.18.0.0/15 holds 131072 addresses */
    if (r == 0) r = 1;            /* skip 198.18.0.0 */
    fake = htonl((198UL << 24) | ((18UL + (ULONG)(r / 65536)) << 16) |
                 (((ULONG)(r / 256) % 256) << 8) | ((ULONG)r % 256));

    FakeSlot *s = &g_state->fake[idx];
    s->fake = fake;
    strncpy(s->host, host, sizeof(s->host) - 1);
    s->host[sizeof(s->host) - 1] = '\0';
    s->seq = (ULONG)n;
    s->inUse = 1;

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

static BOOL WSAAPI HookedConnectEx(
    SOCKET s, const struct sockaddr FAR *name, int namelen,
    PVOID lpSendBuffer, DWORD dwSendDataLength, LPDWORD lpdwBytesSent,
    LPOVERLAPPED lpOverlapped)
{
    struct sockaddr_in rewritten;
    struct sockaddr_storage peer;
    int peerLen = sizeof(peer);
    USHORT localPort = 0;

    if (name && name->sa_family == AF_INET6 && g_state && g_state->blockIPv6) {
        hooklog("[hook] ConnectEx: IPv6 blocked");
        WSASetLastError(WSAEAFNOSUPPORT);
        return FALSE;
    }

    if (g_state && g_state->relayReady && name && name->sa_family == AF_INET &&
        namelen >= (int)sizeof(struct sockaddr_in)) {

        if (getsockname(s, (struct sockaddr *)&peer, &peerLen) == 0) {
            localPort = ntohs(((struct sockaddr_in *)&peer)->sin_port);
        }

        const struct sockaddr_in *in = (const struct sockaddr_in *)name;
        /* Leave loopback alone: the relay itself and local services must work. */
        if ((ntohl(in->sin_addr.s_addr) >> 24) != 127 && localPort != 0) {
            registerMapping(localPort, name, NULL);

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

            if (!g_origConnectEx) {
                hooklog("[hook] ConnectEx orig missing after rewrite, failing closed");
                return FALSE;
            }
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
        return FALSE;
    }
    return g_origConnectEx(s, name, namelen, lpSendBuffer, dwSendDataLength,
                           lpdwBytesSent, lpOverlapped);
}

static int WSAAPI HookedConnect(SOCKET s, const struct sockaddr FAR *name, int namelen) {
    struct sockaddr_in rewritten;
    struct sockaddr_storage peer;
    int peerLen = sizeof(peer);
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
    if (getsockname(s, (struct sockaddr *)&peer, &peerLen) == 0) {
        localPort = ntohs(((struct sockaddr_in *)&peer)->sin_port);
    }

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

    /* Any other non-loopback UDP is dropped when UDP blocking is on. */
    if (sockType == SOCK_DGRAM && g_state && g_state->blockUDP && !isLoopback) {
        hooklog("[hook] connect: UDP to %u.%u.%u.%u:%u blocked",
            (ntohl(in->sin_addr.s_addr) >> 24) & 0xFF, (ntohl(in->sin_addr.s_addr) >> 16) & 0xFF,
            (ntohl(in->sin_addr.s_addr) >> 8) & 0xFF, ntohl(in->sin_addr.s_addr) & 0xFF, port);
        WSASetLastError(WSAECONNREFUSED);
        return SOCKET_ERROR;
    }

    if (g_state && g_state->relayReady && !isLoopback && localPort != 0) {
        registerMapping(localPort, name, NULL);
        rewritten = *in;
        rewritten.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
        rewritten.sin_port = htons(g_state->relayPort);
        hooklog("[hook] connect   s=%llu localPort=%u -> 127.0.0.1:%u",
             (unsigned long long)s, localPort, g_state->relayPort);
        return g_origConnect(s, (const struct sockaddr *)&rewritten, sizeof(rewritten));
    }
    return g_origConnect(s, name, namelen);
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
            if (g_state && g_state->blockUDP) {
                hooklog("[hook] sendto: UDP blocked to port %u", port);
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
            if (g_state && g_state->blockUDP) {
                hooklog("[hook] WSASendTo: UDP blocked to port %u", port);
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

/* dnsapi!DnsQuery_W is a separate path from GetAddrInfoW: it hands back a
   DNS_RECORDW list rather than addrinfo. Chromium and some system components
   use it, so it needs its own rewrite. */
static void rewriteDnsRecordList(PDNS_RECORD head, const char *host) {
    for (PDNS_RECORD r = head; r; r = r->pNext) {
        if (r->wType == DNS_TYPE_A) {
            ULONG fake = fakeForHost(host);
            if (fake != 0) {
                r->Data.A.IpAddress = fake;
                hooklog("[hook] DnsQuery_W %s A -> fake %u.%u.%u.%u", host,
                    (ntohl(fake) >> 24) & 0xFF, (ntohl(fake) >> 16) & 0xFF,
                    (ntohl(fake) >> 8) & 0xFF, ntohl(fake) & 0xFF);
            }
        }
    }
}

static BOOL wideToUtf8(PCWSTR w, char *out, int outLen) {
    if (!w) return FALSE;
    int n = WideCharToMultiByte(CP_UTF8, 0, w, -1, out, outLen - 1, NULL, NULL);
    if (n <= 0) return FALSE;
    out[outLen - 1] = '\0';
    return TRUE;
}

static DNS_STATUS WINAPI HookedDnsQueryW(
    PCWSTR pszName, WORD wType, DWORD Options,
    PVOID pExtra, PDNS_RECORD *ppQueryResultsSet, PVOID *pReserved)
{
    if (!g_state || !g_state->fakeDNS || !pszName || wType != DNS_TYPE_A) {
        /* AAAA is deliberately not suppressed here. GetAddrInfoW calls into
           DnsQuery internally, and returning an error for AAAA makes the whole
           lookup fail. IPv6 is stopped at the addrinfo filter and at connect
           instead, which does not disturb the system resolver. */
        return g_origDnsQueryW(pszName, wType, Options, pExtra, ppQueryResultsSet, pReserved);
    }

    DNS_STATUS st = g_origDnsQueryW(pszName, wType, Options, pExtra, ppQueryResultsSet, pReserved);
    if (st == ERROR_SUCCESS && ppQueryResultsSet && *ppQueryResultsSet) {
        char host[256];
        if (wideToUtf8(pszName, host, sizeof(host))) {
            rewriteDnsRecordList(*ppQueryResultsSet, host);
        }
    }
    return st;
}

static DNS_STATUS WINAPI HookedDnsQueryEx(
    PDNS_QUERY_REQUEST_LOCAL pQueryRequest,
    PDNS_QUERY_RESULT pQueryResults,
    PVOID pCancelHandle)
{
    DNS_STATUS st = g_origDnsQueryEx(pQueryRequest, pQueryResults, pCancelHandle);

    /* Only the synchronous form is rewritten here: in the asynchronous form
       the records are not available until the completion callback runs, which
       this hook cannot observe. AAAA is left untouched for the same reason as
       in DnsQuery_W: GetAddrInfoW depends on it. */
    if (st == ERROR_SUCCESS && pQueryResults && g_state && g_state->fakeDNS &&
        pQueryResults->QueryStatus == ERROR_SUCCESS &&
        pQueryResults->pQueryRecords &&
        pQueryRequest && pQueryRequest->QueryType == DNS_TYPE_A) {
        char host[256];
        if (wideToUtf8(pQueryRequest->QueryName, host, sizeof(host))) {
            rewriteDnsRecordList(pQueryResults->pQueryRecords, host);
        }
    }
    return st;
}

static INT WSAAPI HookedGetAddrInfoW(
    PCWSTR pNodeName, PCWSTR pServiceName,
    const ADDRINFOW *pHints, PADDRINFOW *ppResult)
{
    INT rc = g_origGetAddrInfoW(pNodeName, pServiceName, pHints, ppResult);
    if (rc != 0 || !ppResult || !*ppResult || !pNodeName) return rc;
    if (g_state && !g_state->fakeDNS) return rc;

    char host[256] = {0};
    WideCharToMultiByte(CP_UTF8, 0, pNodeName, -1, host, sizeof(host) - 1, NULL, NULL);
    if (host[0] == '\0' || strchr(host, ':')) return rc;   /* leave IPv6 literals */

    /* When IPv6 is blocked, drop AAAA results so the client cannot pick a
       family that we would only refuse later. */
    if (g_state && g_state->blockIPv6) {
        ADDRINFOW *prev = NULL, *ai = *ppResult;
        while (ai) {
            if (ai->ai_family == AF_INET6) {
                ADDRINFOW *next = ai->ai_next;
                if (prev) prev->ai_next = next; else *ppResult = next;
                ai = next;
                continue;
            }
            prev = ai;
            ai = ai->ai_next;
        }
        if (!*ppResult) {
            hooklog("[hook] GetAddrInfoW %s: only IPv6 results, blocking", host);
            return WSAHOST_NOT_FOUND;
        }
    }

    /* Only rewrite IPv4 results, and only when the caller did not ask for a
       specific family we cannot satisfy with a fake address. */
    for (ADDRINFOW *ai = *ppResult; ai; ai = ai->ai_next) {
        if (ai->ai_family == AF_INET && ai->ai_addr) {
            struct sockaddr_in *in = (struct sockaddr_in *)ai->ai_addr;
            ULONG fake = fakeForHost(host);
            if (fake != 0) {
                in->sin_addr.s_addr = fake;
                hooklog("[hook] GetAddrInfoW %s -> fake %u.%u.%u.%u", host,
                     (ntohl(fake) >> 24) & 0xFF, (ntohl(fake) >> 16) & 0xFF,
                     (ntohl(fake) >> 8) & 0xFF, ntohl(fake) & 0xFF);
            }
            break;
        }
    }
    return rc;
}

/* Returns TRUE when the DLL is confirmed loaded in the child.
   A 32-bit child cannot load this 64-bit DLL, so it is reported as a failure
   and the caller must terminate it rather than let it run unprotected. */
static BOOL injectIntoChild(HANDLE hProcess, DWORD pid) {
    HMODULE self = g_self;
    if (!self) return FALSE;

    /* Refuse 32-bit children explicitly: the PoC ships only hook64.dll. */
    typedef BOOL (WINAPI *PFN_IsWow64Process2)(HANDLE, USHORT *, USHORT *);
    PFN_IsWow64Process2 isWow64Process2 =
        (PFN_IsWow64Process2)GetProcAddress(GetModuleHandleA("kernel32.dll"), "IsWow64Process2");
    if (isWow64Process2) {
        USHORT processMachine = 0, nativeMachine = 0;
        if (isWow64Process2(hProcess, &processMachine, &nativeMachine)) {
            if (processMachine == IMAGE_FILE_MACHINE_I386) {
                hooklog("[hook] inject: child pid=%lu is 32-bit, no hook32.dll; refusing", pid);
                return FALSE;
            }
        }
    }

    char dllPath[MAX_PATH];
    GetModuleFileNameA(self, dllPath, MAX_PATH);

    SIZE_T len = strlen(dllPath) + 1;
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
        (LPTHREAD_START_ROUTINE)GetProcAddress(k32, "LoadLibraryA");
    HANDLE hRemote = CreateRemoteThread(hProcess, NULL, 0, loader, remote, 0, NULL);
    if (!hRemote) {
        hooklog("[hook] inject: CreateRemoteThread failed pid=%lu err=%lu", pid, GetLastError());
        VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        return FALSE;
    }
    WaitForSingleObject(hRemote, 10000);
    DWORD moduleHandle = 0;
    GetExitCodeThread(hRemote, &moduleHandle);
    CloseHandle(hRemote);
    VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);

    if (moduleHandle == 0) {
        hooklog("[hook] inject: LoadLibraryA returned NULL in pid=%lu; refusing", pid);
        return FALSE;
    }
    hooklog("[hook] inject: loaded into child pid=%lu (module=%#lx)", pid, moduleHandle);
    return TRUE;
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

static BOOL installHooks(void) {
    MH_STATUS st;

    st = MH_Initialize();
    if (st != MH_OK && st != MH_ERROR_ALREADY_INITIALIZED) {
        hooklog("[hook] MH_Initialize failed: %s", MH_StatusToString(st));
        return FALSE;
    }

    HMODULE ws2 = GetModuleHandleA("ws2_32.dll");
    if (!ws2) { hooklog("[hook] ws2_32 not loaded"); return FALSE; }

    /* ConnectEx is NOT a DLL export. Intercept WSAIoctl and swap the pointer
       returned by SIO_GET_EXTENSION_FUNCTION_POINTER instead. */
    void *pIoctl = (void *)GetProcAddress(ws2, "WSAIoctl");
    if (pIoctl) {
        st = MH_CreateHook(pIoctl, (LPVOID)&HookedWSAIoctl, (LPVOID *)&g_origWSAIoctl);
        hooklog("[hook] MH_CreateHook WSAIoctl: %s", MH_StatusToString(st));
    } else {
        hooklog("[hook] WSAIoctl not found in ws2_32");
    }

    void *pConnect = (void *)GetProcAddress(ws2, "connect");
    if (pConnect) {
        st = MH_CreateHook(pConnect, (LPVOID)&HookedConnect, (LPVOID *)&g_origConnect);
        hooklog("[hook] MH_CreateHook connect: %s", MH_StatusToString(st));
    }

    void *pGAI = (void *)GetProcAddress(ws2, "GetAddrInfoW");
    if (pGAI) {
        st = MH_CreateHook(pGAI, (LPVOID)&HookedGetAddrInfoW, (LPVOID *)&g_origGetAddrInfoW);
        hooklog("[hook] MH_CreateHook GetAddrInfoW: %s", MH_StatusToString(st));
    }

    void *pSendTo = (void *)GetProcAddress(ws2, "sendto");
    if (pSendTo) {
        st = MH_CreateHook(pSendTo, (LPVOID)&HookedSendTo, (LPVOID *)&g_origSendTo);
        hooklog("[hook] MH_CreateHook sendto: %s", MH_StatusToString(st));
    }

    void *pWSASendTo = (void *)GetProcAddress(ws2, "WSASendTo");
    if (pWSASendTo) {
        st = MH_CreateHook(pWSASendTo, (LPVOID)&HookedWSASendTo, (LPVOID *)&g_origWSASendTo);
        hooklog("[hook] MH_CreateHook WSASendTo: %s", MH_StatusToString(st));
    }

    HMODULE k32 = GetModuleHandleA("kernel32.dll");
    void *pCP = (void *)GetProcAddress(k32, "CreateProcessW");
    if (pCP) {
        st = MH_CreateHook(pCP, (LPVOID)&HookedCreateProcessW, (LPVOID *)&g_origCreateProcessW);
        hooklog("[hook] MH_CreateHook CreateProcessW: %s", MH_StatusToString(st));
    }

    HMODULE dnsapi = LoadLibraryA("dnsapi.dll");
    if (dnsapi) {
        void *pDQW = (void *)GetProcAddress(dnsapi, "DnsQuery_W");
        if (pDQW) {
            st = MH_CreateHook(pDQW, (LPVOID)&HookedDnsQueryW, (LPVOID *)&g_origDnsQueryW);
            hooklog("[hook] MH_CreateHook DnsQuery_W: %s", MH_StatusToString(st));
        }
        void *pDQE = (void *)GetProcAddress(dnsapi, "DnsQueryEx");
        if (pDQE) {
            st = MH_CreateHook(pDQE, (LPVOID)&HookedDnsQueryEx, (LPVOID *)&g_origDnsQueryEx);
            hooklog("[hook] MH_CreateHook DnsQueryEx: %s", MH_StatusToString(st));
        }
    } else {
        hooklog("[hook] dnsapi.dll not loadable, DnsQuery hooks skipped");
    }

    st = MH_EnableHook(MH_ALL_HOOKS);
    hooklog("[hook] MH_EnableHook: %s", MH_StatusToString(st));
    return st == MH_OK;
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

        g_map = OpenFileMappingW(FILE_MAP_ALL_ACCESS, FALSE, MAP_NAME);
        if (!g_map) g_map = CreateFileMappingW(INVALID_HANDLE_VALUE, NULL,
                                               PAGE_READWRITE,
                                               0, sizeof(SharedState), MAP_NAME);
        if (g_map) {
            g_state = (SharedState *)MapViewOfFile(g_map, FILE_MAP_ALL_ACCESS,
                                                   0, 0, sizeof(SharedState));
        }
        if (!g_state) {
            hooklog("[hook] shared mapping unavailable, hooks will pass through");
        } else {
            hooklog("[hook] attached pid=%lu relayPort=%u relayReady=%ld",
                 GetCurrentProcessId(), g_state->relayPort, g_state->relayReady);
        }
        installHooks();
        break;
    }
    case DLL_PROCESS_DETACH:
        uninstallHooks();
        if (g_state) UnmapViewOfFile(g_state);
        if (g_map) CloseHandle(g_map);
        DeleteCriticalSection(&g_lock);
        break;
    }
    return TRUE;
}
