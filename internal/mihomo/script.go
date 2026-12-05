package mihomo

import "fmt"

// ExtensionScript returns the Clash Verge global extension script.
//
// This is the single source for the script text. The UI used to keep its own
// copy, which meant a change to the port or the group name had to be made in Go,
// in JavaScript and in the documentation, and any one of them being missed would
// produce a script that creates a group the backend does not look for. The
// frontend now asks for this text instead of embedding it.
//
// The script is also written with the merge semantics the documentation
// describes: it filters out its own previous entries before adding them, so
// running it twice or alongside the user's own script does not duplicate them.
func ExtensionScript() string {
	return ExtensionScriptForPort(ManagedPort)
}

// ExtensionScriptForPort renders the script for a non-default dedicated port, so
// a manual port setting and the script the user pastes stay consistent.
func ExtensionScriptForPort(port int) string {
	if port <= 0 || port > 65535 {
		port = ManagedPort
	}
	return fmt.Sprintf(`function main(config) {
  const GROUP = %q;
  const PORT = %d;

  // Policy types that are not real nodes. Offering them as selectable members
  // would let the dedicated group resolve to something that never leaves
  // through a proxy.
  const skip = new Set(["DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"]);
  const names = (config.proxies || [])
    .map(p => p && p.name)
    .filter(n => n && !skip.has(n) && !String(n).startsWith("自动选择"));

  if (!names.length) return config;

  // Replaced rather than appended: the script runs after every subscription
  // update, so appending would pile up duplicate groups.
  config["proxy-groups"] = (config["proxy-groups"] || []).filter(g => g.name !== GROUP);
  config["proxy-groups"].unshift({ name: GROUP, type: "select", proxies: names });

  config.listeners = (config.listeners || []).filter(l => l.name !== %q);
  config.listeners.push({
    name: %q,
    type: "socks",
    listen: "127.0.0.1",
    port: PORT,
    proxy: GROUP,
  });

  return config;
}`, GroupName, port, managedListener, managedListener)
}