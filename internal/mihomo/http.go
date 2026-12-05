package mihomo

import (
	"errors"
	"net/http"
)

// get performs an authenticated GET against the controller.
//
// It exists so the routing probes can share one request path with the existing
// calls: header handling, redirect refusal and timeouts are configured on the
// client, and duplicating them per probe is how one probe ends up missing the
// redirect guard.
func (c *client) get(path string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, c.address+path, nil)
	if err != nil {
		return nil, errors.New("无法创建控制接口请求")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("无法连接 Clash 控制接口")
	}
	return resp, nil
}