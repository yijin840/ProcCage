package main

import (
	"fmt"
	"time"

	"ProcCage/internal/control"
)

// verifyChannelForLaunch is the launch gate.
//
// It takes a *fresh* exit measurement rather than trusting the cached one: the
// cache can be minutes old, and a launch decision has to describe the network as
// it is now. The measurement goes through the dedicated channel, so it doubles
// as the channel verification that channel.Decide's VerifyErr describes - a port
// that answers a SOCKS handshake but cannot carry traffic is not a working
// channel.
//
// After that it runs the same reconcile the poll runs and reads the single
// decision from it. LaunchApp must not keep its own copy of the conditions: two
// copies drift, and the one the UI shows would end up being the looser of them.
func (a *App) verifyChannelForLaunch() error {
	if a.closing.Load() {
		return fmt.Errorf("程序正在退出")
	}
	port := a.channelTarget()
	if port == 0 {
		return fmt.Errorf("专用通道未就绪: 专用入口未建立")
	}

	// Fresh verification through the dedicated channel.
	a.egressMu.Lock()
	seq := a.verifySeq.Load()
	info, probeErr := control.ProbeEgress(port)
	if a.verifySeq.Load() == seq {
		a.mu.Lock()
		eg := &a.state.Egress
		if probeErr != nil {
			// Keep the last values but mark them stale: they describe a past
			// moment and must not be read as a current pass.
			if eg.IP != "" {
				eg.Stale = true
			}
			eg.VerifyError = probeErr.Error()
		} else {
			eg.IP = info.IP
			eg.Region = info.Region
			eg.City = info.City
			eg.Country = info.Country
			eg.Org = info.Org
			eg.ASN = info.ASN
			eg.NetType = info.NetType
			eg.Source = info.Source
			eg.CheckedAt = time.Now().Format("2006-01-02 15:04:05")
			eg.Stale = false
			eg.Error = ""
			eg.VerifyError = ""
		}
		a.mu.Unlock()
	}
	a.egressMu.Unlock()

	if probeErr != nil {
		return fmt.Errorf("出口通道验证失败: %w", probeErr)
	}

	// Re-run the unified gate with the fresh sample, then read its verdict.
	a.reconcile()

	a.mu.Lock()
	ready := a.state.ChannelReady
	reason := a.state.LaunchBlockReason
	a.mu.Unlock()
	if !ready {
		if reason == "" {
			reason = "通道未就绪"
		}
		return fmt.Errorf("%s", reason)
	}
	return nil
}
