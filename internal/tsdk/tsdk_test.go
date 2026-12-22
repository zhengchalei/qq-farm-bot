package tsdk

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"qqfarm/internal/logx"
)

// testConfig builds the pinned production TSDK configuration rooted at the repository assets.
func testConfig(t *testing.T) Config {
	t.Helper()
	wasm, err := filepath.Abs(filepath.Join("..", "..", "assets", "tsdk.wasm"))
	if err != nil {
		t.Fatalf("resolve wasm path: %v", err)
	}
	return Config{
		WasmPath:              wasm,
		Version:               "v3.9.0.1797539261",
		SHA256:                "788149d355a1e16252cc38e6f1cbad2af1a8b2ea56aa43288348d2138e66a60a",
		AppID:                 "1112386029",
		GameID:                3167,
		AppKey:                "0",
		DataDir:               t.TempDir(),
		Logger:                logx.New("tsdk-test"),
		DisableNetworkReports: true,
	}
}

// TestRuntimeLifecycle exercises init, encrypt/decrypt, token, user binding, ACE helpers and destroy.
func TestRuntimeLifecycle(t *testing.T) {
	rt := New(testConfig(t))
	if err := rt.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	st := rt.Status()
	if !st.Ready || st.MemoryBytes < 60*1024*1024 {
		t.Fatalf("unexpected status after init: %+v", st)
	}

	plain := []byte("farm-protocol-go-tsdk-check-0123456789")
	enc, err := rt.Encrypt(plain)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if bytes.Equal(enc, plain) {
		t.Fatalf("encrypted body equals plaintext")
	}
	dec, err := rt.Decrypt(enc)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(dec, plain) {
		t.Fatalf("round-trip mismatch: %q", dec)
	}

	token, err := rt.GenerateToken([]byte("abc"))
	if err != nil || token == "" {
		t.Fatalf("GenerateToken: %q %v", token, err)
	}
	if err := rt.BindUser("0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatalf("BindUser: %v", err)
	}
	info, err := rt.GetEncryptedInitInfo()
	if err != nil || info == "" {
		t.Fatalf("GetEncryptedInitInfo: %q %v", info, err)
	}
	if _, err := rt.GetDataToServer(); err != nil {
		t.Fatalf("GetDataToServer: %v", err)
	}
	if err := rt.HeartbeatTick(); err != nil {
		t.Fatalf("HeartbeatTick: %v", err)
	}
	if err := rt.ProcessReceivedData(); err != nil {
		t.Fatalf("ProcessReceivedData: %v", err)
	}
	if err := rt.CheckFunctionArray([]string{"function a() {}"}, 0); err != nil {
		t.Fatalf("CheckFunctionArray: %v", err)
	}
	if err := rt.DetectSpeedHack(30000); err != nil {
		t.Fatalf("DetectSpeedHack: %v", err)
	}

	st = rt.Status()
	if st.EncryptCalls != 1 || st.DecryptCalls != 1 || st.TokenCalls != 1 {
		t.Fatalf("unexpected call counters: %+v", st)
	}
	rt.Destroy()
	if rt.Status().Destroyed != true {
		t.Fatalf("runtime should be destroyed")
	}
	if _, err := rt.Encrypt(plain); err == nil {
		t.Fatalf("Encrypt after Destroy should fail")
	}
}

// TestChecksumMismatch ensures a tampered wasm file is rejected before instantiation.
func TestChecksumMismatch(t *testing.T) {
	cfg := testConfig(t)
	cfg.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	rt := New(cfg)
	if err := rt.Init(); err == nil {
		t.Fatalf("Init should reject checksum mismatch")
	}
	// A failed Init leaves the runtime reusable only with a corrected configuration.
	cfg.WasmPath = filepath.Join(t.TempDir(), "missing.wasm")
	if _, err := os.Stat(cfg.WasmPath); err == nil {
		t.Fatalf("temp path should not exist")
	}
}
