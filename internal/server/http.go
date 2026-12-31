package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"qqfarm/internal/farm"
	"qqfarm/internal/logx"
	"qqfarm/web"
)

// APIHandler serves the embedded web console and the token-protected JSON API.
type APIHandler struct {
	mgr        *Manager
	adminToken string
	logger     *logx.Logger
	mux        *http.ServeMux
}

// NewAPIHandler builds the HTTP handler; adminToken protects every /api route except /api/health.
func NewAPIHandler(mgr *Manager, adminToken string) *APIHandler {
	h := &APIHandler{mgr: mgr, adminToken: adminToken, logger: logx.New("http"), mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /{$}", h.handleIndex)
	h.mux.HandleFunc("GET /index.html", h.handleIndex)
	h.mux.HandleFunc("GET /api/health", h.handleHealth)
	h.mux.Handle("GET /api/status", h.auth(http.HandlerFunc(h.handleStatus)))
	h.mux.Handle("POST /api/accounts", h.auth(http.HandlerFunc(h.handleAddAccount)))
	h.mux.Handle("POST /api/accounts/{id}/code", h.auth(http.HandlerFunc(h.handleSubmitCode)))
	h.mux.Handle("PATCH /api/accounts/{id}", h.auth(http.HandlerFunc(h.handleUpdateAccount)))
	h.mux.Handle("DELETE /api/accounts/{id}", h.auth(http.HandlerFunc(h.handleDeleteAccount)))
	h.mux.Handle("POST /api/napcat/login", h.auth(http.HandlerFunc(h.handleNapcatStart)))
	h.mux.Handle("GET /api/napcat/login/{id}", h.auth(http.HandlerFunc(h.handleNapcatPoll)))
	h.mux.Handle("POST /api/napcat/login/{id}/cancel", h.auth(http.HandlerFunc(h.handleNapcatCancel)))
	h.mux.Handle("POST /api/admin/reload-config", h.auth(http.HandlerFunc(h.handleReloadConfig)))
	h.mux.Handle("POST /api/accounts/{id}/giftcode", h.auth(http.HandlerFunc(h.handleRedeemGiftCode)))
	h.mux.Handle("POST /api/accounts/{id}/probe-mall", h.auth(http.HandlerFunc(h.handleProbeMall)))
	h.mux.Handle("POST /api/accounts/{id}/probe-commerce", h.auth(http.HandlerFunc(h.handleProbeCommerce)))
	h.mux.Handle("POST /api/accounts/{id}/probe-activity", h.auth(http.HandlerFunc(h.handleProbeActivity)))
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Not Found"})
	})
	return h
}

// ServeHTTP dispatches requests through the internal mux.
func (h *APIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	h.mux.ServeHTTP(w, r)
}

// writeJSON sends a JSON response with no-store caching.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, "encoding error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeOK sends the standard { ok: true, data } envelope.
func writeOK(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

// writeError sends the standard { ok: false, error } envelope.
func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
}

// extractToken reads the admin token from X-Admin-Token, Authorization Bearer, or ?token=.
func extractToken(r *http.Request) string {
	if header := r.Header.Get("X-Admin-Token"); header != "" {
		return header
	}
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return r.URL.Query().Get("token")
}

// auth wraps a handler with constant-time admin token verification.
func (h *APIHandler) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := extractToken(r)
		if len(provided) == 0 || subtle.ConstantTimeCompare([]byte(provided), []byte(h.adminToken)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "未授权：请提供有效的 Admin Token"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// decodeBody parses a JSON request body with a 64 KiB limit.
func decodeBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 64*1024))
	if err != nil {
		return errors.New("请求体读取失败")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("请求体不是合法 JSON")
	}
	return nil
}

// handleIndex serves the embedded single-page console.
func (h *APIHandler) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(web.IndexHTML)
}

// handleHealth answers the unauthenticated container health probe.
func (h *APIHandler) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "time": time.Now().Unix()})
}

// handleStatus returns the full multi-account dashboard payload.
func (h *APIHandler) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeOK(w, h.mgr.Status())
}

// handleAddAccount validates a manually captured code and adds a new account.
func (h *APIHandler) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code     string `json:"code"`
		Label    string `json:"label"`
		Strategy string `json:"strategy"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	account, err := h.mgr.AddAccountManual(body.Code, body.Label, body.Strategy)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"id": account.ID, "label": account.Label, "name": account.Name})
}

// handleSubmitCode swaps the login code of an existing account.
func (h *APIHandler) handleSubmitCode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := h.mgr.SubmitAccountCode(id, body.Code); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"id": id})
}

// handleUpdateAccount applies strategy, feature toggles, label, or enabled changes.
func (h *APIHandler) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Enabled  *bool           `json:"enabled"`
		Strategy *string         `json:"strategy"`
		Label    *string         `json:"label"`
		UIN      *string         `json:"uin"`
		Options  *AccountOptions `json:"options"`
		Paused   *bool           `json:"paused"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	patch := AccountPatch{Enabled: body.Enabled, Strategy: body.Strategy, Label: body.Label, UIN: body.UIN, Options: body.Options, Paused: body.Paused}
	account, err := h.mgr.UpdateAccount(id, patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"id": account.ID, "enabled": account.Enabled, "strategy": account.Strategy, "label": account.Label, "uin": account.UIN})
}

// handleDeleteAccount removes an account and stops its worker.
func (h *APIHandler) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.mgr.DeleteAccount(id); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"id": id, "deleted": true})
}

// handleNapcatStart creates a QR scan task for adding an account or refreshing one account code.
func (h *APIHandler) handleNapcatStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID string `json:"accountId"`
		Refresh   bool   `json:"refresh"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	task, err := h.mgr.StartNapcatLogin(strings.TrimSpace(body.AccountID), body.Refresh)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, task)
}

// handleNapcatPoll advances one QR scan task and reports its state.
func (h *APIHandler) handleNapcatPoll(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	poll, err := h.mgr.PollNapcatLogin(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, poll)
}

// handleNapcatCancel cancels a pending QR scan task.
func (h *APIHandler) handleNapcatCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := h.mgr.CancelNapcatLogin(id); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"cancelled": true})
}

// handleRedeemGiftCode redeems one or more gift codes (口令码兑换) sequentially on the account.
func (h *APIHandler) handleRedeemGiftCode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Code  string   `json:"code"`
		Codes []string `json:"codes"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	codes := make([]string, 0, len(body.Codes)+1)
	seen := map[string]bool{}
	add := func(raw string) {
		code := strings.TrimSpace(raw)
		if code != "" && !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	for _, code := range body.Codes {
		add(code)
	}
	add(body.Code)
	if len(codes) == 0 {
		writeError(w, http.StatusBadRequest, errors.New("请输入口令码"))
		return
	}
	if len(codes) > 50 {
		writeError(w, http.StatusBadRequest, errors.New("一次最多兑换 50 个口令码"))
		return
	}
	type result struct {
		Code    string                `json:"code"`
		OK      bool                  `json:"ok"`
		Message string                `json:"message"`
		Rewards []farm.GiftCodeReward `json:"rewards,omitempty"`
	}
	results := make([]result, 0, len(codes))
	success := 0
	for i, code := range codes {
		res, err := h.mgr.RedeemGiftCode(id, code)
		if err != nil {
			results = append(results, result{Code: code, OK: false, Message: err.Error()})
			continue
		}
		success++
		results = append(results, result{Code: code, OK: true, Message: res.Message, Rewards: res.Rewards})
		if i < len(codes)-1 {
			time.Sleep(600 * time.Millisecond)
		}
	}
	writeOK(w, map[string]any{
		"results":      results,
		"successCount": success,
		"failedCount":  len(codes) - success,
	})
}

// handleProbeMall reads mall slots on the account's live connection and returns diagnostics.
func (h *APIHandler) handleProbeMall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Slots []int32 `json:"slots"`
		Scene *int32  `json:"scene"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(body.Slots) == 0 {
		for slot := int32(1); slot <= 12; slot++ {
			body.Slots = append(body.Slots, slot)
		}
	}
	if body.Scene != nil {
		lines, serr := h.mgr.ProbeMallScene(id, body.Slots, *body.Scene)
		if serr != nil {
			writeError(w, http.StatusBadRequest, serr)
			return
		}
		writeOK(w, map[string]any{"lines": lines})
		return
	}
	lines, err := h.mgr.ProbeMall(id, body.Slots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"lines": lines})
}

// handleProbeCommerce gathers extra mall scene and ShopService diagnostics.
func (h *APIHandler) handleProbeCommerce(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	lines, err := h.mgr.ProbeCommerce(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"lines": lines})
}

// handleProbeActivity dumps active activity metadata and raw QingMei query replies.
func (h *APIHandler) handleProbeActivity(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	lines, err := h.mgr.ProbeActivities(id)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, map[string]any{"lines": lines})
}

// handleReloadConfig hot-reloads the data-driven JSON game tables.
func (h *APIHandler) handleReloadConfig(w http.ResponseWriter, r *http.Request) {
	if err := h.mgr.ReloadGameConfig(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeOK(w, h.mgr.gamecfg.Stats())
}
