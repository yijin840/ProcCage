package mihomo

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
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

// getWithTimeout performs an authenticated GET using a custom timeout while
// reusing the client's transport and redirect policy.
func (c *client) getWithTimeout(path string, timeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.address+path, nil)
	if err != nil {
		cancel()
		return nil, errors.New("无法创建控制接口请求")
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	hc := &http.Client{
		Transport:     c.http.Transport,
		CheckRedirect: c.http.CheckRedirect,
		Timeout:       timeout,
	}
	resp, err := hc.Do(req)
	if err != nil {
		cancel()
		return nil, errors.New("无法连接 Clash 控制接口")
	}
	resp.Body = &cancelReadCloser{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}