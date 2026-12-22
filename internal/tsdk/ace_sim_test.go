package tsdk

import (
	"encoding/hex"
	"os"
	"testing"
	"time"

	"qqfarm/internal/logx"
)

// TestAcePayloadSimulation mirrors the live ACE cadence (5 s processing, heartbeat tick at 25 s)
// and prints the first upload payload so it can be compared with the JS reference runtime.
// It only runs when RUN_ACE_SIM=1 because it takes about 35 seconds.
func TestAcePayloadSimulation(t *testing.T) {
	if os.Getenv("RUN_ACE_SIM") != "1" {
		t.Skip("set RUN_ACE_SIM=1 to run the 35s ACE payload simulation")
	}
	dir, err := os.MkdirTemp("", "ace-sim-go-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(dir)
	cfg := testConfig(t)
	cfg.DataDir = dir
	cfg.Logger = logx.New("tsdk-sim")
	rt := New(cfg)
	if err := rt.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer rt.Destroy()
	const openID = "0123456789abcdef0123456789abcdef"
	if err := rt.BindUser(openID); err != nil {
		t.Fatalf("BindUser: %v", err)
	}
	info, _ := rt.GetEncryptedInitInfo()
	t.Logf("initInfo len=%d prefix=%s", len(info), safePrefix(info, 16))
	for i := 1; i <= 7; i++ {
		time.Sleep(5 * time.Second)
		_ = rt.ProcessReceivedData()
		if i%5 == 0 {
			_ = rt.HeartbeatTick()
		}
		data, err := rt.GetDataToServer()
		if err != nil {
			t.Logf("t=%ds GetDataToServer error: %v", i*5, err)
			continue
		}
		t.Logf("t=%ds payload len=%d hex=%s", i*5, len(data), hex.EncodeToString(data))
	}
}

// safePrefix returns at most n leading characters of s for logging.
func safePrefix(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}
