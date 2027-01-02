// Command farmd is the Go multi-account QQ farm daemon and CLI. Running "farmd serve" (the
// default) starts the token-protected web console and the per-account workers (login codes can
// be submitted manually or via scripts/get-code.py; legacy NapCat integration stays optional);
// "farmd observe" is a single-account read-only probe used for local verification of the
// gateway stack. Configuration comes from environment variables so the same binary works
// locally and inside the Docker image.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // embed timezone data so TZ=Asia/Shanghai works in slim containers

	"qqfarm/internal/farm"
	"qqfarm/internal/gateway"
	"qqfarm/internal/logx"
	"qqfarm/internal/server"
	"qqfarm/internal/tsdk"
)

// Pinned protocol defaults verified with the official client 1.18.x; env vars can override the
// TSDK identity when a refreshed wasm or client version is mounted without rebuilding.
const (
	defaultTSDKVersion = "v3.9.0.1798376485"
	defaultTSDKSHA256  = "354e69c49b7cfba706229a0adfd8aca46c235120d537913980670931c25d43d6"
	defaultTSDKAppID   = "1112386029"
	defaultTSDKGameID  = 3167
)

// envOr returns the trimmed environment value or fallback when empty.
func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// envMillis reads a millisecond duration from the environment, falling back when unset or invalid.
func envMillis(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ms < 0 {
		return fallback
	}
	return time.Duration(ms) * time.Millisecond
}

// envUint32 reads an unsigned integer environment value with a fallback.
func envUint32(key string, fallback uint32) uint32 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return fallback
	}
	return uint32(parsed)
}

// randomToken returns n random bytes hex-encoded, used for fallback admin tokens.
func randomToken(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// managerConfig builds the shared daemon configuration from environment variables.
func managerConfig() server.Config {
	return server.Config{
		DataDir:        envOr("FARM_DATA_DIR", "./data"),
		GameConfigDir:  envOr("GAME_CONFIG_DIR", "./gameConfig"),
		TSdkWasmPath:   envOr("TSDK_WASM_PATH", "./assets/tsdk.wasm"),
		TSdkVersion:    envOr("FARM_TSDK_VERSION", defaultTSDKVersion),
		TSdkSHA256:     envOr("FARM_TSDK_SHA256", defaultTSDKSHA256),
		TSdkAppID:      envOr("FARM_TSDK_APP_ID", defaultTSDKAppID),
		TSdkGameID:     envUint32("FARM_TSDK_GAME_ID", defaultTSDKGameID),
		PatrolInterval: envMillis("FARM_PATROL_INTERVAL_MS", 5000*time.Millisecond),
		PatrolJitter:   envMillis("FARM_PATROL_JITTER_MS", 3000*time.Millisecond),
	}
}

// runServe starts the multi-account daemon and blocks until SIGINT/SIGTERM.
func runServe() error {
	logger := logx.New("server")
	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		adminToken = randomToken(24)
		logger.Warnf("未设置 ADMIN_TOKEN，本次进程使用随机 Token（重启后会变化，请在 .env 中固定）")
		fmt.Printf("[farmd] 本次随机管理员 Token：%s\n", adminToken)
	}
	cfg := managerConfig()
	mgr, err := server.NewManager(cfg)
	if err != nil {
		return err
	}
	mgr.Start()

	port := envOr("PORT", "3000")
	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           server.NewAPIHandler(mgr, adminToken),
		ReadHeaderTimeout: 10 * time.Second,
	}
	listenErr := make(chan error, 1)
	go func() {
		logger.Infof("QQ经典农场多账号服务已启动：http://0.0.0.0:%s/ （控制台需要管理员 Token）", port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			listenErr <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-listenErr:
		mgr.Stop()
		return fmt.Errorf("http server: %w", err)
	case sig := <-stop:
		logger.Infof("收到 %v，正在关闭…", sig)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(shutdownCtx)
	mgr.Stop()
	return nil
}

// runObserve logs in with one explicit code, prints the account and farm state, and optionally
// polls every interval seconds until Ctrl+C. It is a read-only verification tool for the Go stack.
func runObserve(args []string) error {
	fs := flag.NewFlagSet("observe", flag.ContinueOnError)
	code := fs.String("code", "", "farm gateway login code")
	watch := fs.Bool("watch", false, "keep refreshing until interrupted")
	intervalSec := fs.Int("interval", 15, "refresh interval in seconds for --watch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*code) == "" {
		return errors.New("observe 需要 --code <登录 code>（例如先在本地运行 npm run capture 获取）")
	}
	cfg := managerConfig()
	tsdkCfg := tsdk.Config{
		WasmPath: cfg.TSdkWasmPath,
		Version:  cfg.TSdkVersion,
		SHA256:   cfg.TSdkSHA256,
		AppID:    cfg.TSdkAppID,
		GameID:   cfg.TSdkGameID,
		AppKey:   "0",
		DataDir:  cfg.DataDir + "/tsdk/cli",
		Logger:   logx.New("tsdk"),
	}
	runtime := tsdk.New(tsdkCfg)
	defer runtime.Destroy()
	client := gateway.NewClient(gateway.Config{Logger: logx.New("network")}, runtime)
	if err := client.Connect(*code); err != nil {
		return err
	}
	defer client.Close("observe 结束")
	state := client.State()
	fmt.Printf("用户：%s  Lv%d  GID=%d  金币=%d  经验=%d\n", state.Name, state.Level, state.GID, state.Gold, state.Exp)
	if len(state.UnlockedSceneIDs) > 0 {
		fmt.Printf("已解锁场景：%v（1=农场，2=牧场）\n", state.UnlockedSceneIDs)
	}

	printFarm := func(label string) error {
		reply, err := farm.GetAllLands(client)
		if err != nil {
			return err
		}
		analysis := farm.Analyze(reply.Lands, client.ServerNowSec())
		fmt.Printf("\n[%s] 农田状态（%s）：%s\n", time.Now().Format("15:04:05"), label, analysis.Summary())
		for _, line := range analysis.FormatLines() {
			fmt.Printf("  %s\n", line)
		}
		return nil
	}
	if err := printFarm("首次"); err != nil {
		return err
	}
	if !*watch {
		return nil
	}
	if *intervalSec < 2 {
		*intervalSec = 2
	}
	ticker := time.NewTicker(time.Duration(*intervalSec) * time.Second)
	defer ticker.Stop()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	for {
		select {
		case <-stop:
			return nil
		case <-ticker.C:
			if !client.IsConnected() {
				return errors.New("连接已断开，请重新获取登录 code")
			}
			if err := printFarm("定时"); err != nil {
				fmt.Fprintf(os.Stderr, "刷新失败：%v\n", err)
			}
		}
	}
}

// main dispatches the subcommand, defaulting to serve.
func main() {
	command := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command = args[0]
		args = args[1:]
	}
	var err error
	switch command {
	case "serve":
		err = runServe()
	case "observe":
		err = runObserve(args)
	case "help", "-h", "--help":
		fmt.Println("用法：farmd [serve|observe --code <code> [--watch]]")
	default:
		err = fmt.Errorf("未知命令：%s（可用：serve、observe）", command)
	}
	if err != nil {
		log.Printf("[错误] %v", err)
		os.Exit(1)
	}
}
