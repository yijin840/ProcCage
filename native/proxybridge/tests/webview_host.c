// Run in out/ after building the core. No interception or elevation required.
// Copy the test executable to msedgewebview2.exe in the same scratch directory.
#include "pb_internal.h"
#include <assert.h>
#include <process.h>

static RuleAction decide(BOOL udp)
{
    DWORD pid = 0;
    UINT32 proxy = 0;
    cache_pid(1, 10000, GetCurrentProcessId(), udp);
    RuleAction result = check_process_rule(1, 10000, 2, 443, udp, &pid, &proxy);
    assert(pid == GetCurrentProcessId());
    return result;
}

int main(int argc, char **argv)
{
    char image[MAX_PROCESS_NAME], host[MAX_PROCESS_NAME];
    DWORD self = GetCurrentProcessId();
    assert(get_process_name_from_pid(self, image, sizeof(image)));
    if (argc == 1)
    {
        assert(!webview_host_path(self, image, host, sizeof(host)));
        assert(_putenv_s("PB_TEST_HOST", image) == 0);
        return _spawnl(_P_WAIT, ".\\msedgewebview2.exe", "runtime", "browser", NULL);
    }
    if (argc == 2)
        return _spawnl(_P_WAIT, ".\\msedgewebview2.exe", "network", argv[1], "child", NULL);

    assert(webview_host_path(self, image, host, sizeof(host)));
    assert(!_stricmp(host, getenv("PB_TEST_HOST")));
    assert(decide(FALSE) == RULE_ACTION_DIRECT);
    UINT32 other = ProxyBridge_AddRule("unrelated.exe", "*", "*", "*", RULE_PROTOCOL_BOTH, RULE_ACTION_BLOCK, 0, FALSE);
    assert(other && decide(TRUE) == RULE_ACTION_DIRECT);
    UINT32 rule = ProxyBridge_AddRule(host, "*", "*", "*", RULE_PROTOCOL_BOTH, RULE_ACTION_BLOCK, 0, FALSE);
    assert(rule && decide(FALSE) == RULE_ACTION_BLOCK && decide(TRUE) == RULE_ACTION_BLOCK);
    assert(ProxyBridge_DeleteRule(rule));
    assert(decide(FALSE) == RULE_ACTION_DIRECT && decide(TRUE) == RULE_ACTION_DIRECT);
    UINT32 config = ProxyBridge_AddProxyConfig(PROXY_TYPE_SOCKS5, "127.0.0.1", 4600, "", "", FALSE);
    assert(config);
    rule = ProxyBridge_AddRule(host, "*", "*", "*", RULE_PROTOCOL_BOTH, RULE_ACTION_PROXY, config, FALSE);
    assert(rule && decide(FALSE) == RULE_ACTION_PROXY && decide(TRUE) == RULE_ACTION_PROXY);
    assert(ProxyBridge_DeleteRule(rule));
    assert(decide(FALSE) == RULE_ACTION_DIRECT);
    puts("WebView2 host rule isolation and removal passed");
    return 0;
}
