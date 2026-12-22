package gateway

import (
	"time"

	"google.golang.org/protobuf/proto"

	"qqfarm/internal/pb"
)

// ACE schedule constants mirror the verified reference cadence: drain inbound data every 5 s,
// heartbeat tick every 25 s, speed check every 30 s, status after 150 s, function check after 180 s.
const (
	aceTickInterval         = 5 * time.Second
	aceHeartbeatEveryTicks  = 5
	aceSpeedCheckEveryTicks = 6
	aceStatusDelay          = 150 * time.Second
	aceFunctionCheckDelay   = 180 * time.Second
	aceUploadTimeout        = 10 * time.Second
)

// aceLoop keeps the TSDK anti-cheat state machine flowing for the lifetime of the session.
// Each tick processes inbound data and drains one upload payload through AceService.AntiData;
// upload failures are logged with a bounded cadence but never stop the schedule because dropping
// the timers would make the session look dead to the anti-cheat backend.
func (c *Client) aceLoop() {
	ticker := time.NewTicker(aceTickInterval)
	defer ticker.Stop()
	started := time.Now()
	lastSpeedCheck := time.Now()
	tick := 0
	statusSent := false
	funcChecked := false
	failures := 0
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		tick++
		if err := c.tsdk.ProcessReceivedData(); err != nil {
			c.logger.Debugf("ACE 数据处理失败: %v", err)
		}
		if tick%aceHeartbeatEveryTicks == 0 {
			if err := c.tsdk.HeartbeatTick(); err != nil {
				c.logger.Warnf("ACE 心跳失败: %v", err)
			}
		}
		if tick%aceSpeedCheckEveryTicks == 0 {
			now := time.Now()
			if err := c.tsdk.DetectSpeedHack(now.Sub(lastSpeedCheck).Milliseconds()); err != nil {
				c.logger.Debugf("ACE 测速检查失败: %v", err)
			}
			lastSpeedCheck = now
		}
		elapsed := time.Since(started)
		if !statusSent && elapsed >= aceStatusDelay {
			if err := c.tsdk.SendStatus(); err == nil {
				statusSent = true
			}
		}
		if !funcChecked && elapsed >= aceFunctionCheckDelay {
			sources := []string{
				"function processReceivedData() {}",
				"function heartbeatTick() {}",
				"function getDataToServer() {}",
				"function sendDataFromServer() {}",
			}
			if err := c.tsdk.CheckFunctionArray(sources, 0); err == nil {
				funcChecked = true
			}
		}
		failures = c.pollAce(failures)
	}
}

// pollAce drains one ACE payload and feeds the server reply back into wasm, returning the
// updated consecutive failure counter.
func (c *Client) pollAce(failures int) int {
	if !c.IsConnected() {
		return failures
	}
	payload, err := c.tsdk.GetDataToServer()
	if err != nil || len(payload) == 0 {
		return failures
	}
	body, err := proto.Marshal(&pb.AntiDataRequest{Data: payload})
	if err != nil {
		return failures
	}
	replyBody, _, err := c.dispatchControl("gamepb.acepb.AceService", "AntiData", body, aceUploadTimeout)
	if err != nil {
		failures++
		if failures <= 3 || failures%10 == 0 {
			c.logger.Warnf("ACE 上报失败(%d): %v", failures, err)
		}
		return failures
	}
	failures = 0
	var reply pb.AntiDataReply
	if proto.Unmarshal(replyBody, &reply) == nil && len(reply.Data) > 0 {
		if err := c.tsdk.SendDataFromServer(reply.Data); err != nil {
			c.logger.Debugf("ACE 回灌失败: %v", err)
		}
	}
	c.logger.Debugf("ACE 上报成功: 发送 %d 字节", len(payload))
	return failures
}
