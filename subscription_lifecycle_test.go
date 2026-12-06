package main

import (
	"errors"
	"testing"

	"ProcCage/internal/config"
)

func TestSubscriptionChangeClearsRememberedNode(t *testing.T) {
	dir := t.TempDir()
	a := &App{cfg: &config.AppConfig{DedicatedNode: "node", SubscriptionID: "old"}, store: config.NewStore(dir), subscriptionLookup: func() (string, error) { return "new", nil }}
	a.refreshDedicated()
	if a.cfg.DedicatedNode != "" || a.cfg.SubscriptionID != "" {
		t.Fatal("旧订阅节点仍被保留")
	}
	loaded, err := a.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DedicatedNode != "" {
		t.Fatal("旧订阅节点仍保存在配置中")
	}
	if a.state.LastError == "" {
		t.Fatal("缺少重新选择提示")
	}
}

func TestSameSubscriptionKeepsRememberedNode(t *testing.T) {
	a := &App{cfg: &config.AppConfig{DedicatedNode: "node", SubscriptionID: "same"}, subscriptionLookup: func() (string, error) { return "same", nil }}
	a.refreshDedicated()
	if a.cfg.DedicatedNode != "node" {
		t.Fatal("同一订阅的节点被清除")
	}
}

func TestUnavailableSubscriptionKeepsSelection(t *testing.T) {
	a := &App{cfg: &config.AppConfig{DedicatedNode: "node", SubscriptionID: "same"}, subscriptionLookup: func() (string, error) { return "", errors.New("temporarily unavailable") }}
	for i := 0; i < 3; i++ {
		a.refreshDedicated()
	}
	if a.cfg.DedicatedNode != "node" {
		t.Fatal("临时读取错误清除了节点")
	}
	if a.subscriptionFailures != 3 {
		t.Fatal("连续失败未记录")
	}
}
