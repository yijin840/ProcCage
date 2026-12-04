package control

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// SystemProxyOn 读取 HKCU\...\Internet Settings 的 ProxyEnable
func SystemProxyOn() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil {
		return false
	}
	return v == 1
}

// TunOn 枚举网卡，按名称特征判断是否存在已启用的 TUN 虚拟网卡
func TunOn() bool {
	// 复用 windows.GetAdaptersAddresses 需要手写缓冲区；用 net.Interfaces 更简洁
	// 但 net.Interfaces 的名称不含 Wintun 描述，故这里用 GetAdaptersAddresses 取 FriendlyName
	const error_BUFFER_OVERFLOW = 111
	size := uint32(15 * 1024)
	for i := 0; i < 3; i++ {
		buf := make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC,
			windows.GAA_FLAG_SKIP_ANYCAST|
				windows.GAA_FLAG_SKIP_MULTICAST|
				windows.GAA_FLAG_SKIP_DNS_SERVER|
				windows.GAA_FLAG_INCLUDE_PREFIX,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == windows.ERROR_BUFFER_OVERFLOW || err == windows.Errno(error_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return false
		}
		addr := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		for addr != nil {
			if addr.OperStatus == windows.IfOperStatusUp && addr.FriendlyName != nil {
				if addr.FriendlyName == nil { addr = addr.Next; continue }
				name := strings.ToLower(windows.UTF16ToString(unsafe.Slice(addr.FriendlyName, 256)))
				if strings.Contains(name, "wintun") ||
					strings.Contains(name, "clash") ||
					strings.Contains(name, "mihomo") ||
					strings.Contains(name, "meta") ||
					strings.Contains(name, "tap") {
					return true
				}
			}
			addr = addr.Next
		}
		return false
	}
	return false
}
