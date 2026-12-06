package main

import "testing"

func TestAnnouncementFilterAvoidsBroadKeywords(t *testing.T) {
	for _, name := range []string{"剩余流量：10 GB", "套餐到期：2026-12-11", "距离下次重置剩余：6 天", "放丢失官网:https://example.invalid", "建议：感到卡顿请切换到专线节点"} {
		if !isAnnouncement(name) {
			t.Errorf("announcement not filtered: %s", name)
		}
	}
	for _, name := range []string{"美国官网节点", "重置测试线路", "建议选择香港", "美国02原生直连"} {
		if isAnnouncement(name) {
			t.Errorf("real-looking node was filtered: %s", name)
		}
	}
}
