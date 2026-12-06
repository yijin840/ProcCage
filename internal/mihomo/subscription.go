package mihomo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// SubscriptionID identifies the active profile without storing its URL or
// credentials. Updates to profile contents and policy choices do not change it.
func SubscriptionID(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "profiles.yaml"))
	if err != nil {
		return "", errors.New("无法读取 Clash 订阅信息")
	}
	return subscriptionID(b)
}

func subscriptionID(b []byte) (string, error) {
	var profiles struct {
		Current string `yaml:"current"`
		Items   []struct {
			UID  string `yaml:"uid"`
			Type string `yaml:"type"`
			URL  string `yaml:"url"`
		} `yaml:"items"`
	}
	if yaml.Unmarshal(b, &profiles) != nil || strings.TrimSpace(profiles.Current) == "" {
		return "", errors.New("无法确认当前 Clash 订阅")
	}
	for _, item := range profiles.Items {
		if item.UID != profiles.Current {
			continue
		}
		if item.Type == "remote" && strings.TrimSpace(item.URL) == "" {
			return "", errors.New("无法确认当前 Clash 订阅地址")
		}
		sum := sha256.Sum256([]byte(item.UID + "\x00" + item.Type + "\x00" + item.URL))
		return hex.EncodeToString(sum[:]), nil
	}
	return "", errors.New("当前 Clash 订阅不存在")
}
