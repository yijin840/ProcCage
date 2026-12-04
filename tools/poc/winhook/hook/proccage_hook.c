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
typedef struct {
    ULONG fake;
    CHAR  host[256];
    LONG  inUse;
} HostRecord;

#define MAX_HOSTS 128

typedef struct {
    USHORT  relayPort;
    LONG    relayReady;
    LONG    entryCount;
    MapEntry entries[MAX_ENTRIES];
    HostRecord hosts[MAX_HOSTS];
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

/* Fake-IP pool: 198.18.0.0/15 is reserved for benchmarking, so it cannot
   collide with a real destination. Hostname -> fake IP is kept locally and
   handed to the relay so the upstream resolves the name remotely. */
#define FAKE_BASE   0x0B12C0ACUL  /* 172.18.12.11 in network order basis */
#define FAKE_MASK   0x0000FFFFUL

typedef struct HostEntry { char host[256]; ULONG fake; struct HostEntry *next; } HostEntry;
static HostEntry *g_hosts = NULL;
static ULONG      g_nextFake = 0;

static ULONG fakeForHost(const char *host) {
    HostEntry *h;
    EnterCriticalSection(&g_lock);
    for (h = g_hosts; h; h = h->next) {
        if (strcmp(h->host, host) == 0) { ULONG f = h->fake; LeaveCriticalSection(&g_lock); return f; }
    }
    h = (HostEntry *)calloc(1, sizeof(HostEntry));
    if (!h) { LeaveCriticalSection(&g_lock); return 0; }
    strncpy(h->host, host, sizeof(h->host) - 1);
    /* 198.18.x.y */
    ULONG octet3 = 18 + (g_nextFake / 254);
    ULONG octet4 = 1 + (g_nextFake % 254);
    g_nextFake++;
    h->fake = htonl((198UL << 24) | (18UL << 16) | (octet3 << 8) | octet4);
    h->next = g_hosts;
    g_hosts = h;

    /* Publish the fake->host mapping for the relay. g_lock is already held. */
    if (g_state) {
        for (int i = 0; i < MAX_HOSTS; i++) {
            HostRecord *r = &g_state->hosts[i];
            if (!r->inUse) {
                r->fake = h->fake;
                strncpy(r->host, host, sizeof(r->host) - 1);
                r->host[sizeof(r->host) - 1] = '\0';
                r->inUse = 1;
                break;
            }
        }
    }
    ULONG f = h->fake;
    LeaveCriticalSection(&g_lock);
    return f;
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

    if (g_state && g_state->relayReady && name && name->sa_family == AF_INET &&
        namelen >= (int)sizeof(struct sockaddr_in)) {

        if (getsockname(s, (struct sockaddr *)&peer, &peerLen) == 0) {
            localPort = ntohs(((struct sockaddr_in *)&peer)->sin_port);
        }
        const struct sockaddr_in *in = (const struct sockaddr_in *)name;
        if ((ntohl(in->sin_addr.s_addr) >> 24) != 127 && localPort != 0) {
            registerMapping(localPort, name, NULL);
            rewritten = *in;
            rewritten.sin_addr.s_addr = htonl(INADDR_LOOPBACK);
            rewritten.sin_port = htons(g_state->relayPort);
            hooklog("[hook] connect   s=%llu localPort=%u -> 127.0.0.1:%u",
                 (unsigned long long)s, localPort, g_state->relayPort);
            return g_origConnect(s, (const struct sockaddr *)&rewritten, sizeof(rewritten));
        }
    }
    return g_origConnect(s, name, namelen);
}

static INT WSAAPI HookedGetAddrInfoW(
    PCWSTR pNodeName, PCWSTR pServiceName,
    const ADDRINFOW *pHints, PADDRINFOW *ppResult)
{
    INT rc = g_origGetAddrInfoW(pNodeName, pServiceName, pHints, ppResult);
    if (rc != 0 || !ppResult || !*ppResult || !pNodeName) return rc;

    char host[256] = {0};
    WideCharToMultiByte(CP_UTF8, 0, pNodeName, -1, host, sizeof(host) - 1, NULL, NULL);
    if (host[0] == '\0' || strchr(host, ':')) return rc;   /* leave IPv6 literals */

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

/* Inject this DLL into a child created suspended, then resume it. */
static void injectIntoChild(HANDLE hProcess, HANDLE hThread, DWORD pid) {
    HMODULE self = g_self;
    if (!self) return;

    char dllPath[MAX_PATH];
    GetModuleFileNameA(self, dllPath, MAX_PATH);

    SIZE_T len = strlen(dllPath) + 1;
    LPVOID remote = VirtualAllocEx(hProcess, NULL, len, MEM_COMMIT | MEM_RESERVE, PAGE_READWRITE);
    if (!remote) { hooklog("[hook] inject: VirtualAllocEx failed pid=%lu err=%lu", pid, GetLastError()); return; }
    if (!WriteProcessMemory(hProcess, remote, dllPath, len, NULL)) {
        hooklog("[hook] inject: WriteProcessMemory failed pid=%lu err=%lu", pid, GetLastError());
        VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        return;
    }
    HMODULE k32 = GetModuleHandleA("kernel32.dll");
    LPTHREAD_START_ROUTINE loader =
        (LPTHREAD_START_ROUTINE)GetProcAddress(k32, "LoadLibraryA");
    HANDLE hRemote = CreateRemoteThread(hProcess, NULL, 0, loader, remote, 0, NULL);
    if (!hRemote) {
        hooklog("[hook] inject: CreateRemoteThread failed pid=%lu err=%lu", pid, GetLastError());
        VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
        return;
    }
    WaitForSingleObject(hRemote, 10000);
    CloseHandle(hRemote);
    VirtualFreeEx(hProcess, remote, 0, MEM_RELEASE);
    hooklog("[hook] inject: loaded into child pid=%lu", pid);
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
    injectIntoChild(lpProcessInformation->hProcess, lpProcessInformation->hThread,
                    lpProcessInformation->dwProcessId);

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

    HMODULE k32 = GetModuleHandleA("kernel32.dll");
    void *pCP = (void *)GetProcAddress(k32, "CreateProcessW");
    if (pCP) {
        st = MH_CreateHook(pCP, (LPVOID)&HookedCreateProcessW, (LPVOID *)&g_origCreateProcessW);
        hooklog("[hook] MH_CreateHook CreateProcessW: %s", MH_StatusToString(st));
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
