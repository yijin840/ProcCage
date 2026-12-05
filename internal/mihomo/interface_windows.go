package mihomo

import (
	"encoding/json"
	"errors"
	"sort"
	"unicode/utf8"

	"ProcCage/internal/winexec"
)

type physicalRoute struct {
	Name   string `json:"name"`
	Metric uint64 `json:"metric"`
}

// PhysicalDefaultInterface identifies an active physical adapter with a
// unique best IPv4 default-route metric. It does not assert that a particular
// proxy is reachable; the caller must probe the dedicated core afterwards.
func PhysicalDefaultInterface() (string, error) {
	routes, err := physicalDefaultRoutes()
	if err != nil {
		return "", err
	}
	return choosePhysicalRoute(routes)
}

// PhysicalDefaultInterfaces returns all eligible adapters in route-metric order
// so a caller can test the same authorized outbound on each one. It never
// changes the user's routes or proxy configuration.
func PhysicalDefaultInterfaces() ([]string, error) {
	routes, err := physicalDefaultRoutes()
	if err != nil {
		return nil, err
	}
	items := orderedPhysicalRoutes(routes)
	if len(items) == 0 {
		return nil, errors.New("没有可用的物理网络默认路由")
	}
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = item.Name
	}
	return names, nil
}

func physicalDefaultRoutes() ([]physicalRoute, error) {
	const script = `$ErrorActionPreference='Stop'; [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false; $physical=@{}; Get-NetAdapter -Physical | Where-Object Status -eq 'Up' | ForEach-Object { $physical[[int]$_.ifIndex]=$_.Name }; $rows=@(Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0' -PolicyStore ActiveStore | ForEach-Object { $i=[int]$_.InterfaceIndex; if ($physical.ContainsKey($i)) { $ip=Get-NetIPInterface -InterfaceIndex $i -AddressFamily IPv4; [PSCustomObject]@{name=$physical[$i];metric=([uint64]$_.RouteMetric+[uint64]$ip.InterfaceMetric)} } }); ConvertTo-Json -InputObject $rows -Compress`
	out, err := winexec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil, errors.New("无法读取物理网络路由")
	}
	if !utf8.Valid(out) { return nil, errors.New("物理网络路由编码无效") }
	var routes []physicalRoute
	if err = json.Unmarshal(out, &routes); err != nil {
		return nil, errors.New("无法解析物理网络路由")
	}
	return routes, nil
}

func choosePhysicalRoute(routes []physicalRoute) (string, error) {
	items := orderedPhysicalRoutes(routes)
	if len(items) == 0 {
		return "", errors.New("没有可用的物理网络默认路由")
	}
	if len(items) > 1 && items[0].Metric == items[1].Metric {
		return "", errors.New("物理网络默认路由有歧义")
	}
	return items[0].Name, nil
}

func orderedPhysicalRoutes(routes []physicalRoute) []physicalRoute {
	best := map[string]uint64{}
	for _, r := range routes {
		if r.Name == "" {
			continue
		}
		if old, ok := best[r.Name]; !ok || r.Metric < old {
			best[r.Name] = r.Metric
		}
	}
	items := make([]physicalRoute, 0, len(best))
	for name, metric := range best {
		items = append(items, physicalRoute{Name: name, Metric: metric})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Metric == items[j].Metric {
			return items[i].Name < items[j].Name
		}
		return items[i].Metric < items[j].Metric
	})
	return items
}
