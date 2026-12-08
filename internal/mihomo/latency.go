package mihomo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	latencyURL       = "http://www.gstatic.com/generate_204"
	latencyTimeoutMS = "5000"
	latencyHTTPWait  = 7 * time.Second
)

// NodeDelay asks the existing controller to test one node. The boolean is
// false only when no controller could be reached; it permits a local fallback.
func NodeDelay(cfg LocalConfig, name string) (int, bool, error) {
	var delay int
	var resultErr error
	query := url.Values{"url": {latencyURL}, "timeout": {latencyTimeoutMS}}
	err := withController(cfg, func(c *client) error {
		resp, err := c.getWithTimeout("/proxies/"+url.PathEscape(name)+"/delay?"+query.Encode(), latencyHTTPWait)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var errBody struct {
				Message string `json:"message"`
			}
			if decErr := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&errBody); decErr == nil && errBody.Message != "" {
				resultErr = fmt.Errorf("测速失败（%s）", errBody.Message)
			} else {
				resultErr = errors.New("测速超时或节点不可用")
			}
			return nil
		}
		var payload struct {
			Delay int `json:"delay"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&payload); err != nil || payload.Delay <= 0 {
			resultErr = errors.New("测速结果无效")
			return nil
		}
		delay = payload.Delay
		return nil
	})
	if err != nil {
		return 0, false, fmt.Errorf("控制接口不可用")
	}
	return delay, true, resultErr
}
