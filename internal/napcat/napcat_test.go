package napcat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"qqfarm/internal/logx"
)

// mockNapCat emulates the NapCat WebUI and qq-miniapp-openauth plugin routes for tests.
type mockNapCat struct {
	mu          sync.Mutex
	credential  string
	sequence    int
	phase       string // logged_out | scanned | logged_in
	qrCalls     int
	refreshCall int
	miniappCall int
	logoutCalls int
	restartCall int
}

// newMockNapCat starts an httptest server implementing the subset of NapCat our client uses.
func newMockNapCat(t *testing.T, napcatToken, pluginToken string) (*mockNapCat, *httptest.Server) {
	t.Helper()
	m := &mockNapCat{phase: "logged_out"}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, status int, payload any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(payload)
	}
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Hash string `json:"hash"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sum := sha256.Sum256([]byte(napcatToken + ".napcat"))
		if body.Hash != hex.EncodeToString(sum[:]) {
			write(w, 200, map[string]any{"code": -1, "message": "Unauthorized"})
			return
		}
		m.mu.Lock()
		m.sequence++
		m.credential = "cred-" + string(rune('0'+m.sequence))
		cred := m.credential
		m.mu.Unlock()
		write(w, 200, map[string]any{"code": 0, "data": map[string]any{"Credential": cred}})
	})
	requireWebUI := func(w http.ResponseWriter, r *http.Request) bool {
		m.mu.Lock()
		cred := m.credential
		m.mu.Unlock()
		if cred == "" || r.Header.Get("Authorization") != "Bearer "+cred {
			write(w, 200, map[string]any{"code": -1, "message": "Unauthorized"})
			return false
		}
		return true
	}
	mux.HandleFunc("/api/QQLogin/CheckLoginStatus", func(w http.ResponseWriter, r *http.Request) {
		if !requireWebUI(w, r) {
			return
		}
		m.mu.Lock()
		phase := m.phase
		m.mu.Unlock()
		switch phase {
		case "logged_in":
			write(w, 200, map[string]any{"code": 0, "data": map[string]any{"isLogin": true, "status": "online"}})
		case "scanned":
			write(w, 200, map[string]any{"code": 0, "data": map[string]any{"isLogin": false, "status": "scanned", "message": "待确认"}})
		default:
			write(w, 200, map[string]any{"code": 0, "data": map[string]any{"isLogin": false, "status": "offline"}})
		}
	})
	mux.HandleFunc("/api/QQLogin/GetQQLoginQrcode", func(w http.ResponseWriter, r *http.Request) {
		if !requireWebUI(w, r) {
			return
		}
		m.mu.Lock()
		m.qrCalls++
		m.mu.Unlock()
		write(w, 200, map[string]any{"code": 0, "data": map[string]any{"qrcode": "https://example.com/qq-login-qr"}})
	})
	mux.HandleFunc("/api/QQLogin/GetQQLoginInfo", func(w http.ResponseWriter, r *http.Request) {
		if !requireWebUI(w, r) {
			return
		}
		write(w, 200, map[string]any{"code": 0, "data": map[string]any{"uin": "10001", "nickname": "测试农场主"}})
	})
	mux.HandleFunc("/api/QQLogin/SetQuickLoginQQ", func(w http.ResponseWriter, r *http.Request) {
		if requireWebUI(w, r) {
			write(w, 200, map[string]any{"code": 0, "data": map[string]any{}})
		}
	})
	mux.HandleFunc("/api/QQLogin/RefreshQRcode", func(w http.ResponseWriter, r *http.Request) {
		if !requireWebUI(w, r) {
			return
		}
		m.mu.Lock()
		m.refreshCall++
		m.mu.Unlock()
		write(w, 200, map[string]any{"code": 0, "data": map[string]any{}})
	})
	mux.HandleFunc("/api/QQLogin/RestartNapCat", func(w http.ResponseWriter, r *http.Request) {
		if !requireWebUI(w, r) {
			return
		}
		m.mu.Lock()
		m.restartCall++
		m.phase = "logged_out"
		m.credential = ""
		m.mu.Unlock()
		write(w, 200, map[string]any{"code": 0, "data": map[string]any{}})
	})
	const pluginPrefix = "/plugin/qq-miniapp-openauth/api"
	requirePlugin := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+pluginToken {
			write(w, 401, map[string]any{"error": "Unauthorized"})
			return false
		}
		return true
	}
	mux.HandleFunc(pluginPrefix+"/status", func(w http.ResponseWriter, r *http.Request) {
		if requirePlugin(w, r) {
			write(w, 200, map[string]any{"ok": true, "ready": true, "uin": "10001", "nickname": "测试农场主"})
		}
	})
	mux.HandleFunc(pluginPrefix+"/miniapp", func(w http.ResponseWriter, r *http.Request) {
		if !requirePlugin(w, r) {
			return
		}
		var body struct {
			AppID string `json:"appId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.AppID != FarmAppID {
			write(w, 400, map[string]any{"ok": false, "error": "bad appId"})
			return
		}
		m.mu.Lock()
		m.miniappCall++
		phase := m.phase
		m.mu.Unlock()
		if phase != "logged_in" {
			write(w, 200, map[string]any{"ok": false, "error": "not logged in"})
			return
		}
		write(w, 200, map[string]any{"ok": true, "operation": "loginWithAppId", "code": "0123456789abcdef0123456789abcdef", "uin": "10001", "nickname": "测试农场主"})
	})
	mux.HandleFunc(pluginPrefix+"/logout", func(w http.ResponseWriter, r *http.Request) {
		if !requirePlugin(w, r) {
			return
		}
		m.mu.Lock()
		m.logoutCalls++
		m.phase = "logged_out"
		m.credential = "" // NapCat invalidates the WebUI credential after logout.
		m.mu.Unlock()
		write(w, 200, map[string]any{"ok": true, "loggedOut": true})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return m, server
}

// TestQrLifecycle walks a scan task from QR creation through confirmation to code fetch and cleanup.
func TestQrLifecycle(t *testing.T) {
	mock, server := newMockNapCat(t, "nc-token", "plugin-token")
	env := map[string]string{
		"NAPCAT_WEBUI_URL":    server.URL + "/api",
		"NAPCAT_OPENAUTH_URL": server.URL + "/plugin/qq-miniapp-openauth/api",
		"NAPCAT_TOKEN":        "nc-token",
		"NAPCAT_PLUGIN_TOKEN": "plugin-token",
		"NAPCAT_LOGIN_TTL_MS": "60000",
	}
	getenv := func(k string) string { return env[k] }
	client := New(logx.New("napcat-test"), getenv, Config{})
	ctx := context.Background()

	if cap := client.Capability(); !cap.Configured {
		t.Fatalf("capability should be configured: %+v", cap)
	}
	missing := New(logx.New("napcat-test"), func(string) string { return "" }, Config{})
	if missing.Capability().Configured {
		t.Fatalf("missing env should not be configured")
	}

	task, err := client.CreateTask(ctx, true)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Status != "waiting_scan" || !strings.HasPrefix(task.QRImage, "data:image/png;base64,") {
		t.Fatalf("unexpected task: %+v", task)
	}
	if mock.qrCalls != 1 || mock.refreshCall != 1 {
		t.Fatalf("expected 1 qr call and 1 refresh, got %d/%d", mock.qrCalls, mock.refreshCall)
	}

	if info, err := client.CheckStatus(ctx, task.TaskID); err != nil || info.Status != "waiting_scan" {
		t.Fatalf("waiting status: %+v %v", info, err)
	}
	mock.mu.Lock()
	mock.phase = "scanned"
	mock.mu.Unlock()
	if info, err := client.CheckStatus(ctx, task.TaskID); err != nil || info.Status != "scanned" {
		t.Fatalf("scanned status: %+v %v", info, err)
	}
	mock.mu.Lock()
	mock.phase = "logged_in"
	mock.mu.Unlock()
	confirmed, err := client.CheckStatus(ctx, task.TaskID)
	if err != nil || confirmed.Status != "confirmed" || confirmed.User == nil || confirmed.User.UIN != "10001" {
		t.Fatalf("confirmed status: %+v %v", confirmed, err)
	}

	result, err := client.FetchCode(ctx, task.TaskID)
	if err != nil || result.Code != "0123456789abcdef0123456789abcdef" || result.UIN != "10001" {
		t.Fatalf("FetchCode: %+v %v", result, err)
	}
	cached, err := client.FetchCode(ctx, task.TaskID)
	if err != nil || cached.Code != result.Code || mock.miniappCall != 1 {
		t.Fatalf("FetchCode should cache result: %+v %v miniappCalls=%d", cached, err, mock.miniappCall)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		client.mu.Lock()
		remaining := len(client.tasks)
		client.mu.Unlock()
		if remaining == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if mock.logoutCalls < 1 || mock.phase != "logged_out" {
		t.Fatalf("expected logout cleanup, calls=%d phase=%s", mock.logoutCalls, mock.phase)
	}
}

// TestCancelTask ensures an unfinished scan task is cancelled and removed cleanly.
func TestCancelTask(t *testing.T) {
	mock, server := newMockNapCat(t, "nc-token", "plugin-token")
	env := map[string]string{
		"NAPCAT_WEBUI_URL":    server.URL + "/api",
		"NAPCAT_OPENAUTH_URL": server.URL + "/plugin/qq-miniapp-openauth/api",
		"NAPCAT_TOKEN":        "nc-token",
		"NAPCAT_PLUGIN_TOKEN": "plugin-token",
	}
	client := New(logx.New("napcat-test"), func(k string) string { return env[k] }, Config{TTL: 60 * time.Second})
	ctx := context.Background()
	task, err := client.CreateTask(ctx, false)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	mock.mu.Lock()
	mock.phase = "scanned"
	mock.mu.Unlock()
	if info, err := client.CheckStatus(ctx, task.TaskID); err != nil || info.Status != "scanned" {
		t.Fatalf("expected scanned task before cancel: %+v %v", info, err)
	}
	if err := client.Cancel(ctx, task.TaskID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if _, err := client.CheckStatus(ctx, task.TaskID); err == nil {
		t.Fatalf("cancelled task should be removed")
	}
	if mock.restartCall < 1 {
		t.Fatalf("cancelling a scanned task should restart NapCat, restarts=%d", mock.restartCall)
	}
}
