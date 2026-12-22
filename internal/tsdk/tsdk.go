// Package tsdk wraps the official QQ miniapp TSDK WebAssembly build that the farm gateway expects.
// The gateway encrypts request bodies with the wasm export table, requires a TSDK-derived
// auth_token bound to the player's open_id after login, and expects ACE anti-cheat traffic; this
// package runs the unmodified official binary on wazero and exposes those operations behind one
// mutex-guarded Runtime per account.
//
// The wasm module is pinned by sha256 and loaded from assets/tsdk.wasm. Host imports emulate the
// miniapp runtime (clock, files under a per-account data directory, device identity, version
// label, runtime table, and optional TQOS reporting). Because wazero modules are single-threaded,
// every exported call takes the runtime mutex; host callbacks invoked from inside wasm call the
// bound exports directly without re-locking so re-entrant calls such as createStats cannot
// deadlock. A failed or destroyed runtime never resurrects: checksum mismatches and export
// mismatches are reported before any network traffic is attempted.
package tsdk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"

	"qqfarm/internal/logx"
)

// Merged data-segment metadata pre-decrypted by the host before the wasm bootstrap runs.
const (
	mergedDataKey      = 1871261153
	mergedDataMetaPtr  = 67371008
	mergedDataMetaLen  = 404
	defaultMaxStringSz = 1024 * 1024

	// QQ host feature-state block inside the verified TSDK wasm: the wasm compares its current
	// block against a reference copy and aborts init-token generation on a single-byte mismatch.
	qqHostFeatureCurrentPtr   = 17288
	qqHostFeatureReferencePtr = 17352
	qqHostFeatureLength       = 64
	qqHostFeatureMismatchIdx  = 1
)

// officialRuntimeTable is the 64-byte fingerprint returned to wasm host import k.
var officialRuntimeTable = [64]byte{
	93, 86, 110, 34, 65, 129, 8, 113, 53, 192, 121, 32, 86, 162, 255, 139,
	217, 70, 223, 0, 45, 176, 85, 103, 234, 116, 120, 194, 206, 7, 176, 222,
	56, 6, 161, 159, 154, 231, 93, 229, 39, 107, 197, 136, 167, 52, 155, 228,
	209, 117, 218, 8, 107, 241, 32, 62, 53, 200, 238,
}

// exportNames lists every wasm export the runtime binds, keyed by semantic name.
var exportNames = map[string]string{
	"createStats": "y", "reportUrls": "z", "createBuffer": "A", "destroyBuffer": "B",
	"getResult": "C", "reportStackHash": "D", "sendStatus": "E", "setFeatureGrayValue": "F",
	"initRuntime": "G", "getEncryptedInitInfo": "H", "getMsgLen": "I", "getMsg": "J",
	"checkFuncArray": "K", "addJsInfo": "L", "sendHeartbeatTick": "M", "getDataToServer": "N",
	"sendDataFromServer": "O", "processReceivedData": "P", "sendToGs": "Q", "sendToGsFast": "R",
	"notify": "S", "notifyUpper": "T", "generateToken": "aa", "encryptData": "ba",
	"decryptData": "ca", "encryptDataV2": "da", "decryptDataV2": "ea", "detectSpeedHack": "fa",
}

// requiredExports are the semantic names that must exist before bootstrap is attempted.
var requiredExports = []string{
	"createBuffer", "destroyBuffer", "getResult", "initRuntime", "sendHeartbeatTick",
	"getDataToServer", "sendDataFromServer", "generateToken", "encryptData", "decryptData",
}

// DeviceInfo overrides the synthetic device identity reported through host import j.
type DeviceInfo struct {
	Model     string
	Platform  string
	System    string
	Brand     string
	DeviceID  string
	DeviceMac string
	IMEI      string
	// UserAgent is reserved for callers that want to pair the fingerprint with HTTP headers.
	UserAgent string
}

// Config describes one TSDK runtime instance (one per farm account).
type Config struct {
	WasmPath string
	Version  string
	SHA256   string
	AppID    string
	GameID   uint32
	AppKey   string
	DataDir  string
	Device   DeviceInfo
	Logger   *logx.Logger
	// DisableNetworkReports turns off asynchronous TQOS POSTs, used by offline tests.
	DisableNetworkReports bool
}

// Status is a diagnostic snapshot of a runtime.
type Status struct {
	Version      string `json:"version"`
	WasmSHA256   string `json:"wasmSha256"`
	Ready        bool   `json:"ready"`
	Destroyed    bool   `json:"destroyed"`
	InitMillis   int64  `json:"initMillis"`
	MemoryBytes  uint32 `json:"memoryBytes"`
	EncryptCalls uint64 `json:"encryptCalls"`
	DecryptCalls uint64 `json:"decryptCalls"`
	TokenCalls   uint64 `json:"tokenCalls"`
}

// Runtime is one initialized TSDK wasm instance bound to a per-account data directory.
type Runtime struct {
	cfg    Config
	logger *logx.Logger

	mu        sync.Mutex
	ctx       context.Context
	rt        wazero.Runtime
	mod       api.Module
	mem       api.Memory
	fns       map[string]api.Function
	ready     bool
	destroyed bool

	initMillis   int64
	encryptCalls atomic.Uint64
	decryptCalls atomic.Uint64
	tokenCalls   atomic.Uint64
	httpClient   *http.Client
	monoStart    time.Time
	emitMu       sync.Mutex
	emitted      map[string]bool
}

// New returns an uninitialized runtime; call Init before use.
func New(cfg Config) *Runtime {
	logger := cfg.Logger
	if logger == nil {
		logger = logx.New("tsdk")
	}
	return &Runtime{
		cfg:        cfg,
		logger:     logger,
		ctx:        context.Background(),
		fns:        map[string]api.Function{},
		httpClient: &http.Client{Timeout: 5 * time.Second},
		monoStart:  time.Now(),
		emitted:    map[string]bool{},
	}
}

// warnOnce logs a warning at most once per key because wasm host callbacks can repeat often.
func (r *Runtime) warnOnce(key, format string, args ...any) {
	r.emitMu.Lock()
	seen := r.emitted[key]
	if !seen {
		r.emitted[key] = true
	}
	r.emitMu.Unlock()
	if !seen {
		r.logger.Warnf(format, args...)
	}
}

// hostAssert traps the wasm call with a readable assertion location (import a.a).
// wazero converts panics raised by host functions into errors returned from the exported call.
func (r *Runtime) hostAssert(ctx context.Context, mod api.Module, expr, file, line, fn uint32) {
	mem := mod.Memory()
	where := "unknown"
	if file != 0 {
		where = readCString(mem, file)
	}
	name := ""
	if fn != 0 {
		name = " " + readCString(mem, fn)
	}
	panic(fmt.Errorf("TSDK assertion: %s at %s:%d%s", readCString(mem, expr), where, line, name))
}

// hostWriteFile implements the synchronous file write import a.b under the runtime data dir.
func (r *Runtime) hostWriteFile(ctx context.Context, mod api.Module, filePtr, dataPtr, encodingPtr uint32) int32 {
	mem := mod.Memory()
	target, err := r.resolveDataPath(readCString(mem, filePtr))
	if err != nil {
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		r.warnOnce("file-write", "TSDK file write unavailable: %v", err)
		return 0
	}
	if err := os.WriteFile(target, []byte(readCString(mem, dataPtr)), 0o600); err != nil {
		r.warnOnce("file-write", "TSDK file write unavailable: %v", err)
		return 0
	}
	return 1
}

// hostStackCapture writes a Go stack trace into the wasm buffer (import a.c).
func (r *Runtime) hostStackCapture(ctx context.Context, mod api.Module, outPtr, capacity uint32) int32 {
	stack := make([]byte, 8192)
	n := runtime.Stack(stack, false)
	return writeCString(mod.Memory(), string(stack[:n]), outPtr, capacity)
}

// hostVersionString exposes the pinned TSDK version label to wasm (import a.d).
func (r *Runtime) hostVersionString(ctx context.Context, mod api.Module, ptr, capacity uint32) int32 {
	return writeCString(mod.Memory(), r.cfg.Version, ptr, capacity)
}

// hostIntegrityVM reports that the JS integrity VM is unavailable (import a.e).
func (r *Runtime) hostIntegrityVM(ctx context.Context, mod api.Module, x uint32) int32 {
	r.warnOnce("acevm", "TSDK JS integrity VM is unavailable outside the miniapp; using the empty-result downgrade.")
	return 0
}

// hostSensors is a no-op touch/gyroscope hook (import a.f).
func (r *Runtime) hostSensors(ctx context.Context, mod api.Module) {
	r.warnOnce("sensors", "TSDK touch and gyroscope input is unavailable outside the miniapp.")
}

// hostReadFile implements the synchronous file read import a.g under the runtime data dir.
func (r *Runtime) hostReadFile(ctx context.Context, mod api.Module, filePtr, outPtr, capacity, encodingPtr uint32) int32 {
	mem := mod.Memory()
	target, err := r.resolveDataPath(readCString(mem, filePtr))
	if err != nil {
		return 0
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return 0
	}
	return writeCString(mem, string(data), outPtr, capacity)
}

// hostClock writes a nanosecond timestamp for clock ids 0..3 (import a.h).
func (r *Runtime) hostClock(ctx context.Context, mod api.Module, clockID, low, high, outPtr uint32) int32 {
	if clockID > 3 {
		return 28
	}
	var value uint64
	if clockID == 0 {
		value = uint64(time.Now().UnixNano())
	} else {
		value = uint64(time.Since(r.monoStart).Nanoseconds())
	}
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[0:4], uint32(value))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(value>>32))
	if !mod.Memory().Write(outPtr, buf[:]) {
		return 28
	}
	return 0
}

// hostUserPath exposes the per-account data directory with a trailing separator (import a.i).
func (r *Runtime) hostUserPath(ctx context.Context, mod api.Module, ptr, capacity uint32) int32 {
	return writeCString(mod.Memory(), r.cfg.DataDir+string(os.PathSeparator), ptr, capacity)
}

// deviceString builds the semicolon-delimited device fingerprint read by wasm (import a.j).
func (r *Runtime) deviceString() string {
	d := r.cfg.Device
	if d.Model == "" && d.Platform == "" && d.System == "" && d.Brand == "" &&
		d.DeviceID == "" && d.DeviceMac == "" && d.IMEI == "" {
		// Verified QQ desktop miniapp device text from the official 2026-12-18 client.
		return "windows;windows;windows 10.0;0;"
	}
	model := d.Model
	if model == "" {
		model = runtime.GOOS + " " + runtime.GOARCH
	}
	platform := d.Platform
	if platform == "" {
		platform = runtime.GOOS
	}
	system := d.System
	if system == "" {
		system = "unknown"
	}
	brand := d.Brand
	if brand == "" {
		brand = "Node.js"
	}
	return fmt.Sprintf("%s;%s;%s;%s;%s;%s;%s;", model, platform, system, brand, d.DeviceID, d.DeviceMac, d.IMEI)
}

// hostDeviceInfo writes the device fingerprint string (import a.j).
func (r *Runtime) hostDeviceInfo(ctx context.Context, mod api.Module, ptr, capacity uint32) int32 {
	return writeCString(mod.Memory(), r.deviceString(), ptr, capacity)
}

// hostRuntimeTable copies the 64-byte official runtime table (import a.k).
func (r *Runtime) hostRuntimeTable(ctx context.Context, mod api.Module, ptr, capacity uint32) int32 {
	if capacity < uint32(len(officialRuntimeTable)) {
		return 0
	}
	if !mod.Memory().Write(ptr, officialRuntimeTable[:]) {
		return 0
	}
	return int32(len(officialRuntimeTable))
}

// hostFlag exposes the QQ host debug-mode flag, which is 0 in the official wrapper (import a.l).
func (r *Runtime) hostFlag(ctx context.Context, mod api.Module) int32 { return 0 }

// hostAppID writes the miniapp app id (imports a.m and a.n).
func (r *Runtime) hostAppID(ctx context.Context, mod api.Module, ptr, capacity uint32) int32 {
	return writeCString(mod.Memory(), r.cfg.AppID, ptr, capacity)
}

// hostFuncIntegrity is a no-op integrity probe for mini-program functions (import a.o).
func (r *Runtime) hostFuncIntegrity(ctx context.Context, mod api.Module, a, b, c, d uint32) {
	r.warnOnce("integrity-functions", "TSDK mini-program function integrity checks are unavailable outside the miniapp.")
}

// hostStat maps a data-directory path to a wasm stats object via the createStats export (import a.p).
func (r *Runtime) hostStat(ctx context.Context, mod api.Module, pathPtr uint32) int32 {
	target, err := r.resolveDataPath(readCString(mod.Memory(), pathPtr))
	if err != nil {
		return 0
	}
	info, err := os.Stat(target)
	if err != nil {
		return 0
	}
	createStats := r.fns["createStats"]
	if createStats == nil {
		return 0
	}
	size := info.Size()
	if size > math.MaxInt32 {
		size = math.MaxInt32
	}
	// Re-entrant call into the same module is safe here because the outer exported call holds r.mu.
	res, err := createStats.Call(ctx,
		api.EncodeU32(uint32(info.Mode())),
		api.EncodeU32(uint32(size)),
		api.EncodeU32(uint32(info.ModTime().UnixMilli())),
		api.EncodeU32(uint32(info.ModTime().UnixMilli())),
	)
	if err != nil || len(res) == 0 {
		return 0
	}
	return int32(api.DecodeI32(res[0]))
}

// hostServerTime writes the current unix time as the wasm clock hint (import a.q).
// The async HTTP date adjustment from the official wrapper is intentionally skipped: wazero
// memory writes from another goroutine would race with wasm execution, and local time suffices.
func (r *Runtime) hostServerTime(ctx context.Context, mod api.Module, outPtr uint32) int32 {
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], uint32(time.Now().Unix()))
	if !mod.Memory().Write(outPtr, buf[:]) {
		return 0
	}
	return 1
}

// hostMemoryGrow refuses to grow the wasm memory beyond its declared maximum (import a.r).
func (r *Runtime) hostMemoryGrow(ctx context.Context, mod api.Module, size uint32) int32 {
	panic(fmt.Errorf("TSDK cannot grow memory to %d bytes", size))
}

// hostNow returns the current time in milliseconds as float64 (import a.s).
func (r *Runtime) hostNow(ctx context.Context, mod api.Module) float64 {
	return float64(time.Now().UnixMilli())
}

// hostAppendFile appends to a file under the runtime data directory (import a.t).
func (r *Runtime) hostAppendFile(ctx context.Context, mod api.Module, filePtr, dataPtr, encodingPtr uint32) int32 {
	mem := mod.Memory()
	target, err := r.resolveDataPath(readCString(mem, filePtr))
	if err != nil {
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return 0
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0
	}
	defer f.Close()
	if _, err := f.WriteString(readCString(mem, dataPtr)); err != nil {
		return 0
	}
	return 1
}

// hostAbort traps the wasm call because the anti-cheat runtime requested an abort (import a.u).
func (r *Runtime) hostAbort(ctx context.Context, mod api.Module) {
	panic(errors.New("TSDK aborted"))
}

// hostTQOS receives a JSON network-report payload and forwards it asynchronously (import a.v).
// Reporting failures are swallowed after a one-time warning so they can never disturb gameplay.
func (r *Runtime) hostTQOS(ctx context.Context, mod api.Module, ptr, length uint32) int32 {
	data, ok := mod.Memory().Read(ptr, length)
	if !ok {
		return 0
	}
	var report struct {
		Message json.RawMessage   `json:"message"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		r.warnOnce("tqos", "TSDK TQOS report rejected: %v", err)
		return 0
	}
	if r.cfg.DisableNetworkReports {
		return 1
	}
	var body []byte
	if len(report.Message) > 0 && report.Message[0] == '"' {
		_ = json.Unmarshal(report.Message, &body)
	} else if len(report.Message) > 0 {
		body = report.Message
	}
	payload := append([]byte(nil), body...)
	headers := report.Headers
	go func() {
		defer func() { _ = recover() }()
		req, err := http.NewRequest(http.MethodPost, "https://api.anticheatexpert.com/tqos", bytes.NewReader(payload))
		if err != nil {
			return
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := r.httpClient.Do(req)
		if err != nil {
			r.warnOnce("tqos", "TSDK TQOS report failed: %v", err)
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	return 1
}

// resolveDataPath confines a wasm-requested relative path to this runtime's data directory.
func (r *Runtime) resolveDataPath(input string) (string, error) {
	value := strings.ReplaceAll(input, "\\", "/")
	relative := strings.TrimLeft(value, "/")
	root := filepath.Clean(r.cfg.DataDir)
	target := filepath.Clean(filepath.Join(root, filepath.FromSlash(relative)))
	if target != root && !strings.HasPrefix(target, root+string(os.PathSeparator)) {
		return "", errors.New("TSDK file path escaped its data directory")
	}
	return target, nil
}

// readCString reads a NUL-terminated string from wasm memory with a defensive length cap.
func readCString(mem api.Memory, ptr uint32) string {
	return readCStringMax(mem, ptr, defaultMaxStringSz)
}

// readCStringMax is readCString with an explicit maximum byte length.
func readCStringMax(mem api.Memory, ptr uint32, max int) string {
	if mem == nil || ptr == 0 || max <= 0 {
		return ""
	}
	var sb strings.Builder
	const chunk = 128
	for offset := 0; offset < max; {
		n := chunk
		if max-offset < n {
			n = max - offset
		}
		buf, ok := mem.Read(ptr+uint32(offset), uint32(n))
		if !ok {
			break
		}
		if idx := bytes.IndexByte(buf, 0); idx >= 0 {
			sb.Write(buf[:idx])
			return sb.String()
		}
		sb.Write(buf)
		offset += n
	}
	return sb.String()
}

// writeCString writes s plus a NUL terminator when it fits; it returns bytes written or 0.
func writeCString(mem api.Memory, s string, ptr, capacity uint32) int32 {
	data := []byte(s)
	if uint64(len(data))+1 > uint64(capacity) {
		return 0
	}
	buf := make([]byte, len(data)+1)
	copy(buf, data)
	if !mem.Write(ptr, buf) {
		return 0
	}
	return int32(len(buf))
}

// writeBytes copies data into wasm memory when it fits, returning bytes written or 0.
func writeBytes(mem api.Memory, data []byte, ptr, capacity uint32) int32 {
	if uint64(len(data)) > uint64(capacity) {
		return 0
	}
	if len(data) == 0 {
		return 0
	}
	if !mem.Write(ptr, data) {
		return 0
	}
	return int32(len(data))
}

// registerHostModule instantiates the "a" import module with all 22 host functions.
func (r *Runtime) registerHostModule(ctx context.Context, rt wazero.Runtime) error {
	builder := rt.NewHostModuleBuilder("a")
	builder.NewFunctionBuilder().WithFunc(r.hostAssert).Export("a")
	builder.NewFunctionBuilder().WithFunc(r.hostWriteFile).Export("b")
	builder.NewFunctionBuilder().WithFunc(r.hostStackCapture).Export("c")
	builder.NewFunctionBuilder().WithFunc(r.hostVersionString).Export("d")
	builder.NewFunctionBuilder().WithFunc(r.hostIntegrityVM).Export("e")
	builder.NewFunctionBuilder().WithFunc(r.hostSensors).Export("f")
	builder.NewFunctionBuilder().WithFunc(r.hostReadFile).Export("g")
	builder.NewFunctionBuilder().WithFunc(r.hostClock).Export("h")
	builder.NewFunctionBuilder().WithFunc(r.hostUserPath).Export("i")
	builder.NewFunctionBuilder().WithFunc(r.hostDeviceInfo).Export("j")
	builder.NewFunctionBuilder().WithFunc(r.hostRuntimeTable).Export("k")
	builder.NewFunctionBuilder().WithFunc(r.hostFlag).Export("l")
	builder.NewFunctionBuilder().WithFunc(r.hostAppID).Export("m")
	builder.NewFunctionBuilder().WithFunc(r.hostAppID).Export("n")
	builder.NewFunctionBuilder().WithFunc(r.hostFuncIntegrity).Export("o")
	builder.NewFunctionBuilder().WithFunc(r.hostStat).Export("p")
	builder.NewFunctionBuilder().WithFunc(r.hostServerTime).Export("q")
	builder.NewFunctionBuilder().WithFunc(r.hostMemoryGrow).Export("r")
	builder.NewFunctionBuilder().WithFunc(r.hostNow).Export("s")
	builder.NewFunctionBuilder().WithFunc(r.hostAppendFile).Export("t")
	builder.NewFunctionBuilder().WithFunc(r.hostAbort).Export("u")
	builder.NewFunctionBuilder().WithFunc(r.hostTQOS).Export("v")
	_, err := builder.Instantiate(ctx)
	return err
}

// Init verifies the wasm checksum, instantiates it on wazero, bootstraps the merged data
// segments, and calls initRuntime with the game id and app key. A failure destroys the runtime
// so a later call cannot observe half-initialized state.
func (r *Runtime) Init() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ready {
		return nil
	}
	if r.destroyed {
		return errors.New("TSDK runtime has been destroyed")
	}
	started := time.Now()
	wasm, err := os.ReadFile(r.cfg.WasmPath)
	if err != nil {
		return fmt.Errorf("read tsdk wasm: %w", err)
	}
	sum := sha256.Sum256(wasm)
	actual := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actual, r.cfg.SHA256) {
		return fmt.Errorf("TSDK WASM checksum mismatch: expected %s, got %s", r.cfg.SHA256, actual)
	}
	if err := os.MkdirAll(r.cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("create tsdk data dir: %w", err)
	}

	rt := wazero.NewRuntime(r.ctx)
	if err := r.registerHostModule(r.ctx, rt); err != nil {
		_ = rt.Close(r.ctx)
		return fmt.Errorf("instantiate TSDK host imports: %w", err)
	}
	cfg := wazero.NewModuleConfig().WithName("tsdk").WithStartFunctions()
	mod, err := rt.InstantiateWithConfig(r.ctx, wasm, cfg)
	if err != nil {
		_ = rt.Close(r.ctx)
		return fmt.Errorf("instantiate TSDK wasm: %w", err)
	}
	r.rt = rt
	r.mod = mod
	r.mem = mod.ExportedMemory("w")
	if r.mem == nil {
		r.cleanupLocked()
		return errors.New("TSDK export mismatch: missing memory w")
	}

	// Bind semantic export names to wasm functions.
	for name, symbol := range exportNames {
		if fn := mod.ExportedFunction(symbol); fn != nil {
			r.fns[name] = fn
		}
	}
	var missing []string
	for _, name := range requiredExports {
		if r.fns[name] == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		r.cleanupLocked()
		return fmt.Errorf("TSDK exports mismatch: missing %s", strings.Join(missing, ", "))
	}

	decryptSegment := mod.ExportedFunction("__mergewasm_shared____wasm_decrypt_strings")
	decryptAll := mod.ExportedFunction("decrypt_all_data")
	bootstrap := mod.ExportedFunction("x")
	if decryptSegment == nil || decryptAll == nil || bootstrap == nil {
		r.cleanupLocked()
		return errors.New("TSDK merged-data bootstrap exports are missing")
	}
	// Official bootstrap order: decrypt metadata, let wasm decrypt its remaining segments, then construct.
	if _, err := decryptSegment.Call(r.ctx, mergedDataMetaPtr, mergedDataMetaLen, mergedDataKey); err != nil {
		r.cleanupLocked()
		return fmt.Errorf("TSDK metadata decrypt failed: %w", err)
	}
	if _, err := decryptAll.Call(r.ctx); err != nil {
		r.cleanupLocked()
		return fmt.Errorf("TSDK data decrypt failed: %w", err)
	}
	if _, err := bootstrap.Call(r.ctx); err != nil {
		r.cleanupLocked()
		return fmt.Errorf("TSDK bootstrap failed: %w", err)
	}

	keyPtr, err := r.allocCStringLocked(r.cfg.AppKey)
	if err != nil {
		r.cleanupLocked()
		return err
	}
	_, callErr := r.fns["initRuntime"].Call(r.ctx, api.EncodeU32(r.cfg.GameID), api.EncodeU32(keyPtr))
	r.freeLocked(keyPtr)
	if callErr != nil {
		r.cleanupLocked()
		return fmt.Errorf("TSDK initRuntime failed: %w", callErr)
	}

	r.ready = true
	r.initMillis = time.Since(started).Milliseconds()
	r.logger.Infof("ACE 初始化成功：%s，耗时 %dms", r.cfg.Version, r.initMillis)
	return nil
}

// cleanupLocked closes wazero state after a failed Init without marking a healthy runtime dead.
func (r *Runtime) cleanupLocked() {
	if r.rt != nil {
		_ = r.rt.Close(r.ctx)
	}
	r.rt = nil
	r.mod = nil
	r.mem = nil
	r.fns = map[string]api.Function{}
	r.ready = false
}

// Destroy closes the wasm runtime; the instance cannot be re-initialized afterwards.
func (r *Runtime) Destroy() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.destroyed {
		return
	}
	if r.rt != nil {
		_ = r.rt.Close(r.ctx)
	}
	r.rt = nil
	r.mod = nil
	r.mem = nil
	r.fns = map[string]api.Function{}
	r.ready = false
	r.destroyed = true
}

// checkReadyLocked guards every exported call; caller must hold r.mu.
func (r *Runtime) checkReadyLocked() error {
	if !r.ready || r.destroyed {
		return errors.New("TSDK runtime is not ready")
	}
	return nil
}

// callLocked invokes a bound export by semantic name and returns raw results.
func (r *Runtime) callLocked(name string, params ...uint64) ([]uint64, error) {
	fn := r.fns[name]
	if fn == nil {
		return nil, fmt.Errorf("TSDK export %s is unavailable", name)
	}
	return fn.Call(r.ctx, params...)
}

// allocLocked allocates wasm-owned memory and returns its pointer; caller must hold r.mu.
func (r *Runtime) allocLocked(size uint32) (uint32, error) {
	if size == 0 {
		size = 1
	}
	res, err := r.callLocked("createBuffer", uint64(size))
	if err != nil {
		return 0, fmt.Errorf("TSDK alloc %d bytes: %w", size, err)
	}
	if len(res) == 0 || uint32(res[0]) == 0 {
		return 0, fmt.Errorf("TSDK failed to allocate %d bytes", size)
	}
	return uint32(res[0]), nil
}

// freeLocked releases wasm-owned memory; zero pointers are ignored.
func (r *Runtime) freeLocked(ptr uint32) {
	if ptr == 0 || r.fns["destroyBuffer"] == nil {
		return
	}
	_, _ = r.fns["destroyBuffer"].Call(r.ctx, uint64(ptr))
}

// allocBytesLocked copies data into wasm memory and returns the pointer.
func (r *Runtime) allocBytesLocked(data []byte) (uint32, error) {
	ptr, err := r.allocLocked(uint32(len(data)))
	if err != nil {
		return 0, err
	}
	if len(data) > 0 && !r.mem.Write(ptr, data) {
		r.freeLocked(ptr)
		return 0, errors.New("TSDK write to wasm memory failed")
	}
	return ptr, nil
}

// allocCStringLocked copies s plus a NUL terminator into wasm memory.
func (r *Runtime) allocCStringLocked(s string) (uint32, error) {
	buf := make([]byte, len(s)+1)
	copy(buf, s)
	return r.allocBytesLocked(buf)
}

// readCStringLocked reads a NUL-terminated string from wasm memory; caller must hold r.mu.
func (r *Runtime) readCStringLocked(ptr uint32, max int) string {
	return readCStringMax(r.mem, ptr, max)
}

// transformLocked performs an in-place wasm transform on a copy of data.
func (r *Runtime) transformLocked(export string, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return []byte{}, nil
	}
	ptr, err := r.allocBytesLocked(data)
	if err != nil {
		return nil, err
	}
	defer r.freeLocked(ptr)
	if _, err := r.callLocked(export, uint64(ptr), uint64(len(data))); err != nil {
		return nil, fmt.Errorf("TSDK %s failed: %w", export, err)
	}
	out, ok := r.mem.Read(ptr, uint32(len(data)))
	if !ok {
		return nil, errors.New("TSDK read from wasm memory failed")
	}
	return append([]byte(nil), out...), nil
}

// Encrypt encrypts a protobuf request body with the official wasm transform.
func (r *Runtime) Encrypt(data []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return nil, err
	}
	out, err := r.transformLocked("encryptData", data)
	if err == nil {
		r.encryptCalls.Add(1)
	}
	return out, err
}

// Decrypt reverses Encrypt, used by offline diagnostic tooling.
func (r *Runtime) Decrypt(data []byte) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return nil, err
	}
	out, err := r.transformLocked("decryptData", data)
	if err == nil {
		r.decryptCalls.Add(1)
	}
	return out, err
}

// GenerateToken asks wasm for a TSDK token string derived from input.
func (r *Runtime) GenerateToken(input []byte) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return "", err
	}
	ptr, err := r.allocBytesLocked(input)
	if err != nil {
		return "", err
	}
	defer r.freeLocked(ptr)
	res, err := r.callLocked("generateToken", uint64(ptr), uint64(len(input)))
	if err != nil {
		return "", fmt.Errorf("TSDK generateToken failed: %w", err)
	}
	if len(res) == 0 || uint32(res[0]) == 0 {
		return "", errors.New("TSDK returned an empty token pointer")
	}
	resultPtr := uint32(res[0])
	defer r.freeLocked(resultPtr)
	text := r.readCStringLocked(resultPtr, 64*1024)
	if text == "" {
		return "", errors.New("TSDK returned an invalid token result")
	}
	r.tokenCalls.Add(1)
	return text, nil
}

// BindUser rebinds the TSDK identity to the logged-in player's open_id via initRuntime.
func (r *Runtime) BindUser(openID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	value := strings.TrimSpace(openID)
	if value == "" {
		return nil
	}
	ptr, err := r.allocCStringLocked(value)
	if err != nil {
		return err
	}
	defer r.freeLocked(ptr)
	if _, err := r.callLocked("initRuntime", uint64(r.cfg.GameID), uint64(ptr)); err != nil {
		return fmt.Errorf("TSDK bindUser failed: %w", err)
	}
	return nil
}

// normalizeQQHostFeatureStateLocked patches the verified QQ host feature-state block before
// the wasm generates its init token. Any layout mismatch other than the known single-byte
// delta is treated as an incompatible wasm build instead of silently patching memory.
func (r *Runtime) normalizeQQHostFeatureStateLocked() error {
	current, ok := r.mem.Read(qqHostFeatureCurrentPtr, qqHostFeatureLength)
	if !ok {
		return errors.New("TSDK QQ host feature state out of bounds (current)")
	}
	reference, ok := r.mem.Read(qqHostFeatureReferencePtr, qqHostFeatureLength)
	if !ok {
		return errors.New("TSDK QQ host feature state out of bounds (reference)")
	}
	mismatches := make([]int, 0, 2)
	for i := 0; i < qqHostFeatureLength; i++ {
		if current[i] != reference[i] {
			mismatches = append(mismatches, i)
		}
	}
	if len(mismatches) == 0 {
		return nil
	}
	curVal := current[qqHostFeatureMismatchIdx]
	refVal := reference[qqHostFeatureMismatchIdx]
	if len(mismatches) != 1 || mismatches[0] != qqHostFeatureMismatchIdx || curVal != (refVal+1)&0xff {
		return fmt.Errorf("TSDK QQ host feature layout mismatch: mismatches=%v", mismatches)
	}
	patched := append([]byte(nil), current...)
	patched[qqHostFeatureMismatchIdx] = refVal
	if !r.mem.Write(qqHostFeatureCurrentPtr, patched) {
		return errors.New("TSDK QQ host feature state write failed")
	}
	return nil
}

// GetEncryptedInitInfo returns the auth_token sent on the first frame after login.
func (r *Runtime) GetEncryptedInitInfo() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return "", err
	}
	if err := r.normalizeQQHostFeatureStateLocked(); err != nil {
		return "", err
	}
	res, err := r.callLocked("getEncryptedInitInfo")
	if err != nil {
		return "", fmt.Errorf("TSDK getEncryptedInitInfo failed: %w", err)
	}
	if len(res) == 0 || uint32(res[0]) == 0 {
		return "", nil
	}
	return r.readCStringLocked(uint32(res[0]), 64*1024), nil
}

// GetDataToServer drains one ACE upload payload queued by the wasm.
func (r *Runtime) GetDataToServer() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return nil, err
	}
	lenPtr, err := r.allocLocked(4)
	if err != nil {
		return nil, err
	}
	defer r.freeLocked(lenPtr)
	if !r.mem.WriteUint32Le(lenPtr, 0) {
		return nil, errors.New("TSDK write length slot failed")
	}
	res, err := r.callLocked("getDataToServer", uint64(lenPtr))
	if err != nil {
		return nil, fmt.Errorf("TSDK getDataToServer failed: %w", err)
	}
	length, ok := r.mem.ReadUint32Le(lenPtr)
	if !ok || len(res) == 0 || uint32(res[0]) == 0 || length == 0 {
		return []byte{}, nil
	}
	data, ok := r.mem.Read(uint32(res[0]), length)
	if !ok {
		return nil, errors.New("TSDK read ACE payload failed")
	}
	return append([]byte(nil), data...), nil
}

// SendDataFromServer feeds an AceService.AntiData reply payload back into the ACE state machine.
func (r *Runtime) SendDataFromServer(data []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	ptr, err := r.allocBytesLocked(data)
	if err != nil {
		return err
	}
	defer r.freeLocked(ptr)
	_, err = r.callLocked("sendDataFromServer", uint64(ptr), uint64(len(data)))
	return err
}

// HeartbeatTick advances the ACE heartbeat state.
func (r *Runtime) HeartbeatTick() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	_, err := r.callLocked("sendHeartbeatTick")
	return err
}

// ProcessReceivedData lets ACE process inbound server data and timers.
func (r *Runtime) ProcessReceivedData() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	_, err := r.callLocked("processReceivedData")
	return err
}

// SendStatus emits the delayed ACE status snapshot.
func (r *Runtime) SendStatus() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	_, err := r.callLocked("sendStatus")
	return err
}

// DetectSpeedHack reports elapsed milliseconds so ACE can flag clock manipulation.
func (r *Runtime) DetectSpeedHack(elapsedMs int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	if r.fns["detectSpeedHack"] == nil {
		return nil
	}
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	_, err := r.callLocked("detectSpeedHack", uint64(uint32(elapsedMs)))
	return err
}

// CheckFunctionArray submits function source strings for the ACE integrity check.
func (r *Runtime) CheckFunctionArray(sources []string, typ int32) error {
	if len(sources) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return err
	}
	if r.fns["checkFuncArray"] == nil {
		return nil
	}
	ptrs := make([]uint32, 0, len(sources))
	for _, src := range sources {
		ptr, err := r.allocCStringLocked(src)
		if err != nil {
			for _, p := range ptrs {
				r.freeLocked(p)
			}
			return err
		}
		ptrs = append(ptrs, ptr)
	}
	defer func() {
		for _, p := range ptrs {
			r.freeLocked(p)
		}
	}()
	array := make([]byte, len(ptrs)*4)
	for i, p := range ptrs {
		binary.LittleEndian.PutUint32(array[i*4:], p)
	}
	arrPtr, err := r.allocBytesLocked(array)
	if err != nil {
		return err
	}
	defer r.freeLocked(arrPtr)
	_, err = r.callLocked("checkFuncArray", uint64(arrPtr), uint64(len(ptrs)), uint64(uint32(typ)))
	return err
}

// GetResult reads the 64-byte ACE result vector for diagnostics.
func (r *Runtime) GetResult() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkReadyLocked(); err != nil {
		return nil, err
	}
	res, err := r.callLocked("getResult")
	if err != nil || len(res) == 0 || uint32(res[0]) == 0 {
		return nil, err
	}
	data, ok := r.mem.Read(uint32(res[0]), 64)
	if !ok {
		return nil, errors.New("TSDK read result vector failed")
	}
	return append([]byte(nil), data...), nil
}

// Status returns a diagnostic snapshot of the runtime and its pinned build identity.
func (r *Runtime) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	var memBytes uint32
	if r.mem != nil {
		memBytes = r.mem.Size()
	}
	return Status{
		Version:      r.cfg.Version,
		WasmSHA256:   r.cfg.SHA256,
		Ready:        r.ready,
		Destroyed:    r.destroyed,
		InitMillis:   r.initMillis,
		MemoryBytes:  memBytes,
		EncryptCalls: r.encryptCalls.Load(),
		DecryptCalls: r.decryptCalls.Load(),
		TokenCalls:   r.tokenCalls.Load(),
	}
}
