package config

import "testing"

func TestDedicatedSelectionPersistsWithoutCredentials(t *testing.T) {
	store := NewStore(t.TempDir())
	cfg := &AppConfig{DedicatedNode: "selected node", SubscriptionID: "hashed-identity", DedicatedInterface: "Ethernet", DedicatedPort: 17898}
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.DedicatedNode != cfg.DedicatedNode || got.SubscriptionID != cfg.SubscriptionID || got.DedicatedInterface != cfg.DedicatedInterface || got.DedicatedPort != cfg.DedicatedPort {
		t.Fatal("dedicated selection did not round-trip")
	}
}
