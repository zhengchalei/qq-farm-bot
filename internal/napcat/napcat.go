// Package napcat drives the NapCat (headless QQNT) WebUI and the qq-miniapp-openauth plugin to
// obtain fresh farm gateway login codes through a mobile QQ scan. A login task runs a strict
// lifecycle: clear any stale QQ session, fetch a login QR, poll until the player confirms and
// NapCat reports the QQ profile, wait for the plugin context to become ready, request the
// miniapp authorization code for app 1112386029, then log the NapCat QQ session out again so
// the player's own QQ client is not displaced.
//
// Only one scan task is active at a time. Tasks live in memory because a QR is valid for about
// two minutes, and WebUI calls re-authenticate once when NapCat rotates its credential after a
// login or restart. Every HTTP request carries a timeout so a hung NapCat container cannot block
// the server indefinitely.
package napcat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"qqfarm/internal/logx"
)

// Defaults for the in-container endpoints and task lifetime.
const (
	DefaultWebUIURL  = "http://127.0.0.1:6099/api"
	DefaultPluginURL = "http://127.0.0.1:6099/plugin/qq-miniapp-openauth/api"
	FarmAppID        = "1112386029"
	defaultTTL       = 120 * time.Second
	// NapCat loads its plugin manager only after QQ login and the plugin HTTP routes can stay
	// unavailable for a couple of minutes after that (observed ~2.5 min on a slow VPS), so
	// readiness is polled for up to four minutes (480 x 500 ms) instead of failing early.
	pluginReadyTries = 480
	pluginReadyWait  = 500 * time.Millisecond
)

// CodeResult is the farm gateway login code plus the QQ identity that authorized it.
type CodeResult struct {
	Code     string `json:"-"`
	UIN      string `json:"uin"`
	Nickname string `json:"nickname"`
}

// QQUser identifies the QQ account logged into NapCat for a scan task.
type QQUser struct {
	UIN      string `json:"uin"`
	Nickname string `json:"nickname"`
}

// PublicTask is the JSON-safe view of a scan task; obtained codes are never exposed here.
type PublicTask struct {
	TaskID    string  `json:"taskId"`
	Status    string  `json:"status"`
	QRImage   string  `json:"qrImage,omitempty"`
	ExpiresAt int64   `json:"expiresAt,omitempty"`
	Error     string  `json:"error,omitempty"`
	User      *QQUser `json:"user,omitempty"`
	Result    *QQUser `json:"result,omitempty"`
}

// Capability reports whether NapCat scanning can be used and which settings are missing.
type Capability struct {
	Configured bool     `json:"configured"`
	Reasons    []string `json:"reasons"`
	WebUIURL   string   `json:"webuiUrl"`
	PluginURL  string   `json:"pluginUrl"`
	KeepLogin  bool     `json:"keepLogin"`
}

// Config is the resolved NapCat connection settings.
type Config struct {
	WebUIURL    string
	PluginURL   string
	Token       string
	PluginToken string
	TTL         time.Duration
	AppID       string
}

// Task tracks one QR scan login in memory.
type Task struct {
	ID        string
	Status    string
	QRImage   string
	CreatedAt time.Time
	ExpiresAt time.Time
	User      *QQUser
	Result    *CodeResult
	Err       string
	timer     *time.Timer
	codeMu    sync.Mutex
}

// Client talks to NapCat WebUI and the miniapp-openauth plugin; safe for concurrent use.
type Client struct {
	logger    *logx.Logger
	getenv    func(string) string
	overrides Config
	http      *http.Client

	mu           sync.Mutex
	credential   string
	tasks        map[string]*Task
	activeTaskID string
}

// New creates a NapCat client reading configuration from getenv (os.Getenv when nil).
// overrides lets tests inject fixed endpoints, tokens, and a shorter task TTL.
func New(logger *logx.Logger, getenv func(string) string, overrides Config) *Client {
	if logger == nil {
		logger = logx.New("napcat")
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	return &Client{
		logger:    logger,
		getenv:    getenv,
		overrides: overrides,
		http:      &http.Client{Timeout: 20 * time.Second},
		tasks:     map[string]*Task{},
	}
}

// readTokenFile returns the trimmed file content, or "" when missing.
func readTokenFile(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// resolve reads configuration on every call so a NapCat token file created after startup is
// picked up without restarting the server.
func (c *Client) resolve() Config {
	fileToken := readTokenFile(c.getenv("NAPCAT_TOKEN_FILE"))
	token := strings.TrimSpace(c.getenv("NAPCAT_TOKEN"))
	if token == "" {
		token = fileToken
	}
	pluginToken := strings.TrimSpace(c.getenv("NAPCAT_PLUGIN_TOKEN"))
	if pluginToken == "" {
		pluginToken = readTokenFile(c.getenv("NAPCAT_PLUGIN_TOKEN_FILE"))
	}
	if pluginToken == "" {
		pluginToken = token
	}
	ttl := defaultTTL
	if raw := strings.TrimSpace(c.getenv("NAPCAT_LOGIN_TTL_MS")); raw != "" {
		if ms, err := time.ParseDuration(raw + "ms"); err == nil && ms > 0 {
			ttl = ms
		}
	}
	cfg := Config{
		WebUIURL:    strings.TrimRight(c.getenv("NAPCAT_WEBUI_URL"), "/"),
		PluginURL:   strings.TrimRight(c.getenv("NAPCAT_OPENAUTH_URL"), "/"),
		Token:       token,
		PluginToken: pluginToken,
		TTL:         ttl,
		AppID:       strings.TrimSpace(c.getenv("NAPCAT_FARM_APP_ID")),
	}
	if cfg.WebUIURL == "" {
		cfg.WebUIURL = DefaultWebUIURL
	}
	if cfg.PluginURL == "" {
		cfg.PluginURL = DefaultPluginURL
	}
	if cfg.AppID == "" {
		cfg.AppID = FarmAppID
	}
	// Non-empty override fields win over the environment.
	if c.overrides.WebUIURL != "" {
		cfg.WebUIURL = strings.TrimRight(c.overrides.WebUIURL, "/")
	}
	if c.overrides.PluginURL != "" {
		cfg.PluginURL = strings.TrimRight(c.overrides.PluginURL, "/")
	}
	if c.overrides.Token != "" {
		cfg.Token = c.overrides.Token
	}
	if c.overrides.PluginToken != "" {
		cfg.PluginToken = c.overrides.PluginToken
	}
	if c.overrides.TTL > 0 {
		cfg.TTL = c.overrides.TTL
	}
	if c.overrides.AppID != "" {
		cfg.AppID = c.overrides.AppID
	}
	return cfg
}

// Capability reports whether the token and endpoints are present.
func (c *Client) Capability() Capability {
	cfg := c.resolve()
	reasons := []string{}
	if cfg.Token == "" {
		path := c.getenv("NAPCAT_TOKEN_FILE")
		if path == "" {
			path = "NAPCAT_TOKEN"
		}
		reasons = append(reasons, fmt.Sprintf("未读取到 NapCat Token（%s 不存在或为空）", path))
	}
	if cfg.PluginToken == "" {
		reasons = append(reasons, "扫码插件 Token 为空")
	}
	if cfg.WebUIURL == "" {
		reasons = append(reasons, "NAPCAT_WEBUI_URL 为空")
	}
	if cfg.PluginURL == "" {
		reasons = append(reasons, "NAPCAT_OPENAUTH_URL 为空")
	}
	return Capability{Configured: len(reasons) == 0, Reasons: reasons, WebUIURL: cfg.WebUIURL, PluginURL: cfg.PluginURL, KeepLogin: c.KeepLogin()}
}

// KeepLogin reports whether the NapCat QQ session should stay logged in after fetching a
// miniapp code. When enabled, farmd can ask the plugin for fresh codes automatically after a
// restart or code expiry instead of requiring the user to scan/reopen the miniapp again.
// The trade-off is that NapCat holds the same QQ account online on the server, which may
// displace a desktop QQ login.
func (c *Client) KeepLogin() bool {
	switch strings.ToLower(strings.TrimSpace(c.getenv("NAPCAT_KEEP_LOGIN"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// releaseTask releases a scan task's slot after code exchange; in keep-login mode the QQ
// session is preserved so later code refreshes work without another QR scan.
func (c *Client) releaseTask(ctx context.Context, id string) error {
	cleanup := "logout"
	if c.KeepLogin() {
		cleanup = ""
	}
	return c.release(ctx, id, cleanup)
}

// isAuthError recognises auth failures so callers can re-login to the NapCat WebUI once.
func isAuthError(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "unauthorized") || strings.Contains(lower, "credential") ||
		strings.Contains(message, "凭证") || strings.Contains(message, "认证") ||
		strings.Contains(message, "登录失败") || strings.Contains(lower, "401")
}

// requestJSON sends a JSON request and decodes the response object; non-2xx becomes an error.
func (c *Client) requestJSON(ctx context.Context, method, url, token string, body any, timeout time.Duration) (map[string]any, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, url, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接 NapCat: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	payload := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &payload)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := firstString(payload, "error", "message")
		if message == "" {
			message = fmt.Sprintf("NapCat HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(message)
	}
	return payload, nil
}

// normalize flattens NapCat WebUI envelopes that nest fields under data and result.
func normalize(input map[string]any) map[string]any {
	out := map[string]any{}
	copyInto := func(src map[string]any) {
		for k, v := range src {
			out[k] = v
		}
	}
	copyInto(input)
	if data, ok := input["data"].(map[string]any); ok {
		copyInto(data)
		if result, ok := data["result"].(map[string]any); ok {
			copyInto(result)
		}
	}
	if result, ok := input["result"].(map[string]any); ok {
		copyInto(result)
	}
	return out
}

// asString reads a string field from a decoded JSON object.
func asString(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		if v != nil {
			return fmt.Sprint(v)
		}
	}
	return ""
}

// firstString returns the first non-empty string among keys.
func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(asString(m, k)); s != "" {
			return s
		}
	}
	return ""
}

// asBool reads a boolean field.
func asBool(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

// asInt reads a numeric field regardless of whether JSON decoded it as float64 or string.
func asInt(m map[string]any, key string) int64 {
	v, ok := m[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		parsed, _ := n.Int64()
		return parsed
	case string:
		var parsed int64
		_, _ = fmt.Sscanf(strings.TrimSpace(n), "%d", &parsed)
		return parsed
	default:
		return 0
	}
}

// setCredential updates the cached WebUI credential under the mutex.
func (c *Client) setCredential(value string) {
	c.mu.Lock()
	c.credential = value
	c.mu.Unlock()
}

// getCredential reads the cached WebUI credential under the mutex.
func (c *Client) getCredential() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.credential
}

// webUILogin logs in to the NapCat WebUI with sha256("<token>.napcat") and stores the Credential.
func (c *Client) webUILogin(ctx context.Context) error {
	cfg := c.resolve()
	if cfg.Token == "" {
		return errors.New("NapCat WebUI 登录失败：未配置 Token")
	}
	sum := sha256.Sum256([]byte(cfg.Token + ".napcat"))
	login, err := c.requestJSON(ctx, http.MethodPost, cfg.WebUIURL+"/auth/login", "", map[string]any{
		"hash": hex.EncodeToString(sum[:]),
	}, 15*time.Second)
	if err != nil {
		return err
	}
	flat := normalize(login)
	if code, ok := login["code"]; ok && asInt(map[string]any{"code": code}, "code") != 0 {
		return errors.New("NapCat WebUI 登录失败：Token 不正确或开启了 2FA")
	}
	credential := asString(flat, "Credential")
	if credential == "" {
		return errors.New("NapCat WebUI 登录失败：Token 不正确或开启了 2FA")
	}
	c.setCredential(credential)
	return nil
}

// webUI calls one NapCat WebUI action, re-authenticating and retrying once on an auth error.
func (c *Client) webUI(ctx context.Context, action string, body map[string]any) (map[string]any, error) {
	cfg := c.resolve()
	if c.getCredential() == "" {
		if err := c.webUILogin(ctx); err != nil {
			return nil, err
		}
	}
	if body == nil {
		body = map[string]any{}
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		payload, err := c.requestJSON(ctx, http.MethodPost, cfg.WebUIURL+action, c.getCredential(), body, 15*time.Second)
		if err == nil {
			if code, ok := payload["code"]; ok && asInt(map[string]any{"code": code}, "code") != 0 {
				message := firstString(payload, "message", "error")
				if message == "" {
					message = "NapCat WebUI 请求失败"
				}
				err = errors.New(message)
			}
		}
		if err == nil {
			return normalize(payload), nil
		}
		lastErr = err
		if attempt == 0 && isAuthError(err.Error()) {
			// NapCat reports stale credentials as HTTP 200 with code -1 and message Unauthorized.
			if loginErr := c.webUILogin(ctx); loginErr != nil {
				return nil, loginErr
			}
			continue
		}
		break
	}
	if lastErr != nil && isAuthError(lastErr.Error()) {
		return nil, errors.New("NapCat WebUI 鉴权失败：Token 与 NapCat 实际配置不一致")
	}
	return nil, lastErr
}

// pluginRequest calls one miniapp-openauth plugin route with the plugin bearer token.
func (c *Client) pluginRequest(ctx context.Context, action, method string, body map[string]any, timeout time.Duration) (map[string]any, error) {
	cfg := c.resolve()
	payload, err := c.requestJSON(ctx, method, cfg.PluginURL+action, cfg.PluginToken, body, timeout)
	if err != nil {
		if isAuthError(err.Error()) {
			return nil, errors.New("扫码插件鉴权失败：插件 Token 与 NapCat 不一致")
		}
		return nil, err
	}
	return normalize(payload), nil
}

// hasQQSession reports whether a WebUI login-state payload indicates an existing QQ session.
func hasQQSession(state map[string]any) bool {
	return asBool(state, "isLogin") || asBool(state, "isOffline")
}

// getLoginState reads the NapCat QQ login state; "QQ Is Logined" errors mean a session exists.
func (c *Client) getLoginState(ctx context.Context) (map[string]any, error) {
	state, err := c.webUI(ctx, "/QQLogin/CheckLoginStatus", nil)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "qq is logined") {
			return map[string]any{"isLogin": true, "message": err.Error()}, nil
		}
		return nil, err
	}
	return state, nil
}

// logout logs the headless QQ session out and verifies it is gone, restarting NapCat as fallback.
func (c *Client) logout(ctx context.Context) error {
	_, _ = c.webUI(ctx, "/QQLogin/SetQuickLoginQQ", map[string]any{"uin": ""})
	payload, err := c.pluginRequest(ctx, "/logout", http.MethodPost, nil, 15*time.Second)
	if err != nil {
		return err
	}
	if !asBool(payload, "ok") || !asBool(payload, "loggedOut") {
		msg := firstString(payload, "error")
		if msg == "" {
			msg = "NapCat 注销失败"
		}
		return errors.New(msg)
	}
	time.Sleep(250 * time.Millisecond)
	if state, err := c.webUI(ctx, "/QQLogin/CheckLoginStatus", nil); err == nil && !hasQQSession(state) {
		return nil
	}
	return c.restartNapcat(ctx)
}

// restartNapcat restarts NapCat and waits up to about seven seconds for the QQ session to vanish.
func (c *Client) restartNapcat(ctx context.Context) error {
	if _, err := c.webUI(ctx, "/QQLogin/RestartNapCat", nil); err != nil {
		return err
	}
	// A restart always invalidates the WebUI credential.
	c.setCredential("")
	for i := 0; i < 24; i++ {
		if i == 0 {
			time.Sleep(time.Second)
		} else {
			time.Sleep(250 * time.Millisecond)
		}
		state, err := c.webUI(ctx, "/QQLogin/CheckLoginStatus", nil)
		if err == nil && !hasQQSession(state) {
			return nil
		}
	}
	return errors.New("NapCat 重启后仍未确认退出登录")
}

// clearStaleSession logs out any QQ session lingering in NapCat before a new QR is requested.
func (c *Client) clearStaleSession(ctx context.Context) {
	state, err := c.getLoginState(ctx)
	if err == nil && hasQQSession(state) {
		_ = c.logout(ctx)
		return
	}
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "qq is logined") {
		_ = c.logout(ctx)
	}
}

// toQRDataURL converts a NapCat QR payload (data URL, base64 PNG, or text) into a PNG data URL.
func toQRDataURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(value), "data:image/") {
		return value, nil
	}
	if len(value) > 128 && isBase64(value) {
		return "data:image/png;base64," + value, nil
	}
	png, err := qrcode.Encode(value, qrcode.Medium, 280)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// isBase64 reports whether s looks like pure base64 without whitespace.
func isBase64(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=') {
			return false
		}
	}
	return true
}

// randomTaskID returns a 36-char hex id for a scan task.
func randomTaskID() string {
	buf := make([]byte, 18)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// publicTask builds the JSON-safe view of a task without exposing any obtained login code.
func publicTask(task *Task) *PublicTask {
	view := &PublicTask{
		TaskID:    task.ID,
		Status:    task.Status,
		QRImage:   task.QRImage,
		ExpiresAt: task.ExpiresAt.UnixMilli(),
		Error:     task.Err,
		User:      task.User,
	}
	if task.Result != nil {
		view.Result = &QQUser{UIN: task.Result.UIN, Nickname: task.Result.Nickname}
	}
	return view
}

// getTask returns the task by id or an error when unknown.
func (c *Client) getTask(id string) (*Task, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	task, ok := c.tasks[id]
	if !ok {
		return nil, errors.New("登录任务不存在或已过期")
	}
	return task, nil
}

// expireTask marks a task expired and releases its QQ session when the QR lifetime elapses.
func (c *Client) expireTask(id string) {
	task, err := c.getTask(id)
	if err != nil {
		return
	}
	c.mu.Lock()
	if task.Result != nil {
		c.mu.Unlock()
		return
	}
	task.Status = "expired"
	task.Err = "二维码已过期，请重新获取"
	c.mu.Unlock()
	_ = c.release(context.Background(), id, "")
}

// release stops the task timer, runs the requested cleanup, and removes the task from the map.
func (c *Client) release(ctx context.Context, id, cleanup string) error {
	c.mu.Lock()
	task, ok := c.tasks[id]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	if task.timer != nil {
		task.timer.Stop()
		task.timer = nil
	}
	c.mu.Unlock()
	var err error
	switch cleanup {
	case "logout":
		err = c.logout(ctx)
	case "restart":
		err = c.restartNapcat(ctx)
	}
	c.mu.Lock()
	if cur, ok := c.tasks[id]; ok && cur == task {
		delete(c.tasks, id)
		if c.activeTaskID == id {
			c.activeTaskID = ""
		}
	}
	c.mu.Unlock()
	return err
}

// CreateTask creates a new scan-login task and returns its QR image as a data URL.
// Any expired previous task or stale QQ session is cleared first; refresh forces a QR refresh.
func (c *Client) CreateTask(ctx context.Context, refresh bool) (*PublicTask, error) {
	capability := c.Capability()
	if !capability.Configured {
		return nil, fmt.Errorf("NapCat 扫码登录未配置：%s", strings.Join(capability.Reasons, "；"))
	}
	cfg := c.resolve()

	c.mu.Lock()
	active := c.tasks[c.activeTaskID]
	c.mu.Unlock()
	if active != nil && active.ExpiresAt.After(time.Now()) && active.Result == nil {
		return publicTask(active), nil
	}
	if active != nil {
		cleanup := ""
		if active.Status == "confirmed" {
			cleanup = "logout"
		}
		_ = c.release(ctx, active.ID, cleanup)
	}

	c.clearStaleSession(ctx)
	if refresh {
		if _, err := c.webUI(ctx, "/QQLogin/RefreshQRcode", nil); err != nil {
			// Refreshing fails when the QQ core is offline after a logout; acquireQRCode recovers.
			c.logger.Debugf("NapCat 刷新二维码失败，将直接重新获取：%v", err)
		}
		time.Sleep(300 * time.Millisecond)
	}
	result, err := c.acquireQRCode(ctx)
	if err != nil {
		return nil, err
	}
	raw := firstString(result, "qrcode", "qrCode", "qrUrl", "qr_url", "image", "base64")
	if raw == "" {
		return nil, errors.New("NapCat 未返回登录二维码")
	}
	qrImage, err := toQRDataURL(raw)
	if err != nil {
		return nil, fmt.Errorf("生成二维码图片失败：%w", err)
	}
	now := time.Now()
	task := &Task{
		ID:        randomTaskID(),
		Status:    "waiting_scan",
		QRImage:   qrImage,
		CreatedAt: now,
		ExpiresAt: now.Add(cfg.TTL),
	}
	// The timer releases the task shortly after the QR lifetime so stale QQ sessions do not linger.
	task.timer = time.AfterFunc(cfg.TTL+10*time.Millisecond, func() { c.expireTask(task.ID) })
	c.mu.Lock()
	c.tasks[task.ID] = task
	c.activeTaskID = task.ID
	c.mu.Unlock()
	return publicTask(task), nil
}

// acquireQRCode fetches a login QR and recovers from states where NapCat's QQ core is offline.
// After a QQ logout the login service can report "QRCode Get Error" or QR refresh timeouts until
// NapCat is restarted; restarting the login service reinitializes it and yields a fresh QR.
func (c *Client) acquireQRCode(ctx context.Context) (map[string]any, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		result, err := c.webUI(ctx, "/QQLogin/GetQQLoginQrcode", nil)
		if err == nil {
			if firstString(result, "qrcode", "qrCode", "qrUrl", "qr_url", "image", "base64") != "" {
				return result, nil
			}
			err = errors.New("NapCat 未返回登录二维码")
		}
		lastErr = err
		if strings.Contains(strings.ToLower(err.Error()), "qq is logined") {
			_ = c.logout(ctx)
			continue
		}
		c.logger.Infof("NapCat 获取二维码失败（%v），重启 NapCat 登录服务后重试…", err)
		if restartErr := c.restartLoginService(ctx); restartErr != nil {
			c.logger.Warnf("重启 NapCat 失败：%v", restartErr)
			time.Sleep(2 * time.Second)
			continue
		}
		if result, waitErr := c.waitForQRCode(ctx, 25*time.Second); waitErr == nil {
			return result, nil
		} else {
			lastErr = waitErr
			c.logger.Warnf("重启后仍未拿到二维码：%v", waitErr)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("NapCat 未返回登录二维码")
	}
	return nil, lastErr
}

// restartLoginService asks NapCat to restart its QQ login process and clears the cached WebUI
// credential, which a restart always invalidates. Callers poll for the QR afterwards.
func (c *Client) restartLoginService(ctx context.Context) error {
	if _, err := c.webUI(ctx, "/QQLogin/RestartNapCat", nil); err != nil {
		return err
	}
	c.setCredential("")
	time.Sleep(4 * time.Second)
	return nil
}

// waitForQRCode polls GetQQLoginQrcode until a QR URL is returned or timeout elapses.
func (c *Client) waitForQRCode(ctx context.Context, timeout time.Duration) (map[string]any, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		result, err := c.webUI(ctx, "/QQLogin/GetQQLoginQrcode", nil)
		if err == nil {
			if firstString(result, "qrcode", "qrCode", "qrUrl", "qr_url", "image", "base64") != "" {
				return result, nil
			}
			err = errors.New("NapCat 未返回登录二维码")
		}
		lastErr = err
		time.Sleep(time.Second)
	}
	if lastErr == nil {
		lastErr = errors.New("等待 NapCat 二维码超时")
	}
	return nil, lastErr
}

// CheckStatus polls NapCat for the scan state and updates the task in place.
// Confirmation requires isLogin plus a non-empty uin so a half-logged-in state cannot trigger
// miniapp authorization prematurely.
func (c *Client) CheckStatus(ctx context.Context, id string) (*PublicTask, error) {
	task, err := c.getTask(id)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if task.Result != nil {
		view := publicTask(task)
		c.mu.Unlock()
		return view, nil
	}
	if time.Now().After(task.ExpiresAt) {
		if task.timer != nil {
			task.timer.Stop()
			task.timer = nil
		}
		if task.Status != "expired" {
			task.Status = "expired"
			if task.Err == "" {
				task.Err = "二维码已过期，请重新获取"
			}
		}
		c.mu.Unlock()
		go func() { _ = c.release(context.Background(), id, "") }()
		return publicTask(task), nil
	}
	c.mu.Unlock()

	state, err := c.getLoginState(ctx)
	if err != nil {
		return nil, err
	}
	text := strings.ToLower(asString(state, "status") + " " + asString(state, "message"))
	if asBool(state, "isLogin") {
		if info, infoErr := c.webUI(ctx, "/QQLogin/GetQQLoginInfo", nil); infoErr == nil {
			user := &QQUser{
				UIN:      firstString(info, "uin", "user_id", "qq"),
				Nickname: firstString(info, "nickname", "nick", "name"),
			}
			if user.UIN != "" {
				c.mu.Lock()
				task.User = user
				task.Status = "confirmed"
				c.mu.Unlock()
			}
		}
	} else if strings.Contains(text, "scanned") || strings.Contains(text, "待确认") || strings.Contains(text, "等待确认") || strings.Contains(text, "已扫码") {
		c.mu.Lock()
		task.Status = "scanned"
		c.mu.Unlock()
	} else if strings.Contains(text, "expired") || strings.Contains(text, "timeout") || strings.Contains(text, "过期") || strings.Contains(text, "失效") {
		c.mu.Lock()
		task.Status = "expired"
		task.Err = "二维码已过期，请重新获取"
		c.mu.Unlock()
	}
	return publicTask(task), nil
}

// FetchCode exchanges a confirmed scan for the farm miniapp authorization code.
// The NapCat QQ session is logged out asynchronously after the code is returned so the player's
// own QQ client is released promptly; repeated calls return the cached code.
func (c *Client) FetchCode(ctx context.Context, id string) (*CodeResult, error) {
	task, err := c.getTask(id)
	if err != nil {
		return nil, err
	}
	task.codeMu.Lock()
	defer task.codeMu.Unlock()
	if task.Result != nil {
		return task.Result, nil
	}
	if _, err := c.CheckStatus(ctx, id); err != nil {
		return nil, err
	}
	c.mu.Lock()
	status := task.Status
	c.mu.Unlock()
	if status != "confirmed" {
		return nil, errors.New("请先完成 QQ 扫码确认")
	}
	return c.requestMiniAppCode(ctx, task)
}

// requestMiniAppCode waits for the plugin to become ready, asks for the miniapp code, and
// schedules QQ logout cleanup after success.
func (c *Client) requestMiniAppCode(ctx context.Context, task *Task) (*CodeResult, error) {
	cfg := c.resolve()
	ready := false
	lastProblem := "插件尚未就绪"
	for i := 0; i < pluginReadyTries; i++ {
		health, err := c.pluginRequest(ctx, "/status", http.MethodGet, nil, 5*time.Second)
		if err != nil {
			lastProblem = err.Error()
		} else if asBool(health, "ok") && asBool(health, "ready") {
			ready = true
			break
		} else if asBool(health, "ok") {
			lastProblem = "ready=false"
		} else {
			// Keep a short snippet of unexpected responses (HTML fallback, missing ok field, ...)
			// so the console log explains what NapCat returned while the plugin is still loading.
			raw, _ := json.Marshal(health)
			snippet := string(raw)
			if len(snippet) > 90 {
				snippet = snippet[:90] + "…"
			}
			lastProblem = "unexpected response: " + snippet
		}
		if i > 0 && i%20 == 0 {
			c.logger.Infof("等待 NapCat 扫码插件就绪…（已等待 %d 秒：%s）", i/2, lastProblem)
		}
		time.Sleep(pluginReadyWait)
	}
	if !ready {
		// Use a fresh context so logout cleanup still runs when the caller context is near expiry.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		if err := c.releaseTask(cleanupCtx, task.ID); err != nil {
			c.logger.Warnf("NapCat 清理登录态失败：%v", err)
		}
		cancel()
		return nil, fmt.Errorf("QQ 已确认登录，但扫码插件上下文尚未就绪（%s），请重试", lastProblem)
	}

	result, err := c.pluginRequest(ctx, "/miniapp", http.MethodPost, map[string]any{
		"appId": cfg.AppID, "interactive": true,
	}, cfg.TTL)
	if err != nil {
		_ = c.releaseTask(ctx, task.ID)
		return nil, fmt.Errorf("获取小程序授权 code 失败：%w", err)
	}
	code := firstString(result, "code")
	if code == "" && asString(result, "operation") == "loginWithAppId" {
		code = firstString(result, "result")
	}
	if !asBool(result, "ok") || code == "" {
		msg := firstString(result, "error")
		if msg == "" {
			msg = "NapCat 插件未返回小程序授权 code"
		}
		_ = c.releaseTask(ctx, task.ID)
		return nil, errors.New(msg)
	}
	identity := &CodeResult{
		Code:     code,
		UIN:      firstString(result, "uin"),
		Nickname: firstString(result, "nickname"),
	}
	c.mu.Lock()
	if identity.UIN == "" && task.User != nil {
		identity.UIN = task.User.UIN
	}
	if identity.Nickname == "" && task.User != nil {
		identity.Nickname = task.User.Nickname
	}
	task.Result = identity
	task.Status = "done"
	if task.timer != nil {
		task.timer.Stop()
		task.timer = nil
	}
	c.mu.Unlock()

	if c.KeepLogin() {
		// Keep the headless QQ session online so FetchCodeFromSession can issue fresh miniapp
		// codes after farmd restarts or a stored code expires without another QR scan.
		c.mu.Lock()
		if cur, ok := c.tasks[task.ID]; ok && cur == task {
			delete(c.tasks, task.ID)
			if c.activeTaskID == task.ID {
				c.activeTaskID = ""
			}
		}
		c.mu.Unlock()
		return identity, nil
	}

	// Free the QQ session right away so the player's own QQ client is not displaced; cleanup
	// failures mark the task cleanup_failed for diagnostics but still release the slot so the
	// manager's idle guard can retry the logout on its next tick.
	go func() {
		logoutErr := c.logout(context.Background())
		if logoutErr != nil {
			c.logger.Warnf("NapCat 注销失败：%v", logoutErr)
			c.mu.Lock()
			task.Status = "cleanup_failed"
			task.Err = logoutErr.Error()
		}
		c.mu.Lock()
		if cur, ok := c.tasks[task.ID]; ok && cur == task {
			delete(c.tasks, task.ID)
			if c.activeTaskID == task.ID {
				c.activeTaskID = ""
			}
		}
		c.mu.Unlock()
	}()
	return identity, nil
}

// FetchCodeFromSession requests a fresh farm miniapp code from the currently logged-in
// NapCat QQ session (kept online by NAPCAT_KEEP_LOGIN) without any QR scan.
func (c *Client) FetchCodeFromSession(ctx context.Context, expectedUIN string) (*CodeResult, error) {
	cfg := c.resolve()
	health, err := c.pluginRequest(ctx, "/status", http.MethodGet, nil, 8*time.Second)
	if err != nil {
		return nil, fmt.Errorf("扫码插件不可用：%w", err)
	}
	if !asBool(health, "ok") || !asBool(health, "ready") {
		return nil, errors.New("NapCat 当前没有已登录的 QQ 会话")
	}
	uin := firstString(health, "uin")
	if expectedUIN != "" && uin != "" && uin != expectedUIN {
		return nil, fmt.Errorf("NapCat 当前登录的 QQ（%s）与账号（%s）不一致", uin, expectedUIN)
	}
	result, err := c.pluginRequest(ctx, "/miniapp", http.MethodPost, map[string]any{
		"appId": cfg.AppID, "interactive": true,
	}, cfg.TTL)
	if err != nil {
		return nil, fmt.Errorf("获取小程序授权 code 失败：%w", err)
	}
	code := firstString(result, "code")
	if code == "" && asString(result, "operation") == "loginWithAppId" {
		code = firstString(result, "result")
	}
	if !asBool(result, "ok") || code == "" {
		msg := firstString(result, "error")
		if msg == "" {
			msg = "NapCat 插件未返回小程序授权 code"
		}
		return nil, errors.New(msg)
	}
	return &CodeResult{
		Code:     code,
		UIN:      firstString(result, "uin"),
		Nickname: firstString(result, "nickname"),
	}, nil
}

// EnsureLoggedOut logs out any QQ session lingering in NapCat when no scan task is active.
// It returns true when a session was found and successfully logged out; the manager's idle
// guard calls it periodically so a failed scan or cleanup never leaves the player's QQ displaced.
func (c *Client) EnsureLoggedOut(ctx context.Context) (bool, error) {
	if c.KeepLogin() {
		return false, nil
	}
	c.mu.Lock()
	active := c.activeTaskID != ""
	c.mu.Unlock()
	if active {
		return false, nil
	}
	state, err := c.getLoginState(ctx)
	if err != nil {
		return false, err
	}
	if !hasQQSession(state) {
		return false, nil
	}
	if err := c.logout(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// Cancel cancels an unfinished task and cleans up any partial QQ login in NapCat.
func (c *Client) Cancel(ctx context.Context, id string) error {
	task, err := c.getTask(id)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	if task.Result != nil {
		c.mu.Unlock()
		return nil
	}
	previous := task.Status
	task.Status = "cancelled"
	task.Err = ""
	c.mu.Unlock()
	cleanup := ""
	switch previous {
	case "confirmed":
		cleanup = "logout"
	case "scanned":
		cleanup = "restart"
	}
	return c.release(ctx, id, cleanup)
}

// Dispose stops timers and best-effort logs out any QQ session held by NapCat during shutdown.
func (c *Client) Dispose(ctx context.Context) {
	if c.KeepLogin() {
		return
	}
	c.mu.Lock()
	for _, task := range c.tasks {
		if task.timer != nil {
			task.timer.Stop()
		}
	}
	c.tasks = map[string]*Task{}
	c.activeTaskID = ""
	c.mu.Unlock()
	state, err := c.getLoginState(ctx)
	if err == nil && hasQQSession(state) {
		_ = c.logout(ctx)
	}
}
