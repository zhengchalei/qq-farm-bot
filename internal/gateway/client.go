package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"qqfarm/internal/logx"
	"qqfarm/internal/pb"
	"qqfarm/internal/tsdk"
)

// UserState is the latest known player profile, updated from login and server notifications.
type UserState struct {
	GID              int64   `json:"gid"`
	Name             string  `json:"name"`
	Level            int64   `json:"level"`
	Gold             int64   `json:"gold"`
	Exp              int64   `json:"exp"`
	Coupon           int64   `json:"coupon"`
	Diamond          int64   `json:"diamond"`
	GoldBean         int64   `json:"goldBean"`
	OpenID           string  `json:"openId"`
	Avatar           string  `json:"avatar"`
	LoginMode        string  `json:"loginMode"`
	UnlockedSceneIDs []int32 `json:"unlockedSceneIds"`
	ClientVersion    string  `json:"clientVersion"`
}

// rpcResult is delivered to a waiting RPC caller by the read loop.
type rpcResult struct {
	body []byte
	meta *pb.Meta
	err  error
}

// Client owns one gateway WebSocket session for one farm account; it is single-use per connection.
type Client struct {
	cfg    Config
	tsdk   *tsdk.Runtime
	logger *logx.Logger

	mu               sync.Mutex
	state            UserState
	clientSeq        int64
	serverSeq        int64
	pending          map[int64]chan rpcResult
	conn             *websocket.Conn
	ready            bool
	closedByUser     bool
	initialGateToken string
	serverTimeMs     int64
	localAtSync      time.Time
	// lastInbound is refreshed by every inbound frame so the heartbeat loop can detect a
	// silently blackholed socket (TCP open but the gateway stopped replying).
	lastInbound time.Time

	writeMu          sync.Mutex
	businessMu       sync.Mutex
	lastBusinessSent time.Time
	// inflightMu keeps at most one RPC in flight on the socket across business, heartbeat, and
	// ACE traffic. The gateway blackholes the connection when a second request (observed with
	// AntiData/Heartbeat at the 25 s mark) is sent before the previous reply arrives.
	inflightMu sync.Mutex

	done      chan struct{}
	closeOnce sync.Once

	onLands func(lands []*pb.LandInfo)
	onClose func(reason string)
	onBasic func(basic *pb.BasicInfo)
}

// NewClient creates a disconnected client bound to one TSDK runtime; call Connect next.
func NewClient(cfg Config, runtime *tsdk.Runtime) *Client {
	cfg = cfg.Normalized()
	return &Client{
		cfg:       cfg,
		tsdk:      runtime,
		logger:    cfg.Logger,
		clientSeq: 1,
		pending:   map[int64]chan rpcResult{},
		done:      make(chan struct{}),
	}
}

// SetOnLands registers a callback invoked (on its own goroutine) when the player's own lands change.
func (c *Client) SetOnLands(fn func(lands []*pb.LandInfo)) { c.onLands = fn }

// SetOnClose registers a callback invoked once when an established session drops unexpectedly.
func (c *Client) SetOnClose(fn func(reason string)) { c.onClose = fn }

// SetOnBasic registers a callback invoked when a basic-info notification arrives.
func (c *Client) SetOnBasic(fn func(basic *pb.BasicInfo)) { c.onBasic = fn }

// IsConnected reports whether the socket is open and PlayerLogin has completed.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready && c.conn != nil
}

// State returns a copy of the current player profile.
func (c *Client) State() UserState {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.state
	state.UnlockedSceneIDs = append([]int32(nil), c.state.UnlockedSceneIDs...)
	return state
}

// ClientVersion returns the client version currently in effect for this session.
func (c *Client) ClientVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.ClientVersion
}

// syncServerTime anchors the extrapolated server clock from a seconds or milliseconds timestamp.
func (c *Client) syncServerTime(value int64) {
	if value <= 0 {
		return
	}
	ms := value
	if value < 1_000_000_000_000 {
		ms = value * 1000
	}
	c.mu.Lock()
	c.serverTimeMs = ms
	c.localAtSync = time.Now()
	c.mu.Unlock()
}

// ServerNowSec returns the extrapolated server time in seconds, falling back to local time.
func (c *Client) ServerNowSec() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverTimeMs == 0 {
		return time.Now().Unix()
	}
	return (c.serverTimeMs + time.Since(c.localAtSync).Milliseconds()) / 1000
}

// adoptServerVersion applies a newer client version advertised by the server.
func (c *Client) adoptServerVersion(info *pb.VersionInfo, source string) {
	if info == nil {
		return
	}
	for _, candidate := range []string{info.VersionForce, info.VersionRecommend} {
		candidate = strings.TrimSpace(candidate)
		next, ok := parseClientVersion(candidate)
		if !ok {
			continue
		}
		c.mu.Lock()
		current, curOK := parseClientVersion(c.cfg.ClientVersion)
		changed := !curOK || compareVersions(next, current) > 0
		previous := c.cfg.ClientVersion
		if changed {
			c.cfg.ClientVersion = candidate
			c.state.ClientVersion = candidate
		}
		c.mu.Unlock()
		if changed {
			c.logger.Infof("%s版本信息更新客户端版本：%s -> %s", source, previous, candidate)
		}
		return
	}
}

// gatewayToken builds a random token shaped like the official AceManager.randomStr output.
func gatewayToken() string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	length := 64 + int(buf[0])%64
	out := make([]byte, 0, length+1)
	raw := make([]byte, length)
	_, _ = rand.Read(raw)
	for _, b := range raw {
		out = append(out, alphabet[int(b)%len(alphabet)])
	}
	return string(append(out, '='))
}

// Connect dials the gateway, starts the read loop, and completes PlayerLogin before returning.
// A non-2xx handshake (for example HTTP 400 for an expired QQ code) is returned as an error that
// includes the status code so callers can distinguish invalid codes from transient failures.
func (c *Client) Connect(code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return errors.New("connect requires a login code")
	}
	if err := c.tsdk.Init(); err != nil {
		return err
	}
	c.mu.Lock()
	version := c.cfg.ClientVersion
	c.mu.Unlock()
	resourceVersion := strings.SplitN(version, "_", 2)[0]
	target := fmt.Sprintf("%s?platform=%s&os=%s&ver=%s&code=%s&openID=",
		c.cfg.ServerURL, url.QueryEscape(c.cfg.Platform), url.QueryEscape(c.cfg.OS),
		url.QueryEscape(version), url.QueryEscape(code))
	header := http.Header{}
	header.Set("Origin", "https://gate-obt.nqf.qq.com")
	header.Set("Referer", fmt.Sprintf("https://appservice.qq.com/1112386029/%s/page-frame.html", resourceVersion))

	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 15 * time.Second
	c.logger.Infof("连接网关 %s (ver=%s)", c.cfg.ServerURL, version)
	conn, resp, err := dialer.Dial(target, header)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("websocket handshake failed: %w (HTTP %d)", err, resp.StatusCode)
		}
		return fmt.Errorf("websocket dial failed: %w", err)
	}
	conn.SetReadLimit(16 * 1024 * 1024)
	// Protocol-level pong counts as inbound traffic for the idle detector; without it a long
	// stretch of quiet pings could look like a silent connection.
	conn.SetPongHandler(func(string) error {
		c.mu.Lock()
		c.lastInbound = time.Now()
		c.mu.Unlock()
		return nil
	})

	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	go c.readLoop(conn)
	go c.wsPingLoop(conn)

	if err := c.sendLogin(version); err != nil {
		c.closeInternal("登录失败", true)
		return err
	}
	c.mu.Lock()
	c.ready = true
	c.lastInbound = time.Now()
	c.mu.Unlock()
	if !c.cfg.DisableHeartbeat {
		go c.heartbeatLoop()
	}
	if !c.cfg.DisableAce {
		go c.aceLoop()
	}
	return nil
}

// sendLogin performs PlayerLogin and applies the reply: profile, server clock, server version,
// TSDK user binding, and the one-shot auth_token for the following frame.
func (c *Client) sendLogin(version string) error {
	req := &pb.PlayerLoginRequest{
		DeviceInfo:  &pb.DeviceInfo{ClientVersion: version, SysSoftware: "Windows"},
		SceneId:     "1234567",
		ReportData:  &pb.ReportData{MinigameChannel: "other-qq", MinigamePlatid: 2},
		GameSceneId: 1,
	}
	body, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	replyBody, _, err := c.dispatchControl("gamepb.userpb.UserService", "PlayerLogin", body, c.cfg.RPCTimeout)
	if err != nil {
		return err
	}
	var reply pb.PlayerLoginReply
	if err := proto.Unmarshal(replyBody, &reply); err != nil {
		return fmt.Errorf("decode PlayerLoginReply: %w", err)
	}
	basic := reply.Basic
	if basic == nil || basic.Gid <= 0 {
		return errors.New("登录响应缺少有效账号信息")
	}
	unlocked := make([]int32, 0, len(reply.UnlockedSceneIds))
	unlocked = append(unlocked, reply.UnlockedSceneIds...)
	c.mu.Lock()
	c.state = UserState{
		GID:              basic.Gid,
		Name:             basic.Name,
		Level:            basic.Level,
		Gold:             basic.Gold,
		Exp:              basic.Exp,
		OpenID:           strings.TrimSpace(basic.OpenId),
		Avatar:           basic.AvatarUrl,
		LoginMode:        "player",
		UnlockedSceneIDs: unlocked,
		ClientVersion:    version,
	}
	openID := c.state.OpenID
	c.mu.Unlock()
	if reply.TimeNowMillis > 0 {
		c.syncServerTime(reply.TimeNowMillis)
	}
	c.adoptServerVersion(reply.VersionInfo, "登录")

	if err := c.tsdk.BindUser(openID); err != nil {
		c.logger.Warnf("TSDK 绑定用户失败: %v", err)
	}
	token, err := c.tsdk.GetEncryptedInitInfo()
	if err != nil {
		return fmt.Errorf("get TSDK init token: %w", err)
	}
	c.mu.Lock()
	c.initialGateToken = token
	c.mu.Unlock()
	st := c.State()
	c.logger.Infof("登录成功：%s (Lv%d) GID=%d 金币=%d 场景=%v", st.Name, st.Level, st.GID, st.Gold, st.UnlockedSceneIDs)
	return nil
}

// encodeFrame allocates a sequence number, encrypts the body, consumes the one-shot auth token
// if armed, and marshals the gatepb.Message.
func (c *Client) encodeFrame(service, method string, body []byte) (int64, []byte, error) {
	c.mu.Lock()
	seq := c.clientSeq
	c.clientSeq++
	serverSeq := c.serverSeq
	token := c.initialGateToken
	tokenSource := "tsdk-init"
	if token == "" {
		token = gatewayToken()
		tokenSource = "random"
	} else {
		c.initialGateToken = ""
	}
	c.mu.Unlock()
	c.logger.Debugf("-> %s.%s seq=%d body=%dB token=%s", service, method, seq, len(body), tokenSource)

	finalBody := body
	if len(body) > 0 {
		enc, err := c.tsdk.Encrypt(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encrypt %s.%s: %w", service, method, err)
		}
		finalBody = enc
	}
	msg := &pb.Message{
		Meta: &pb.Meta{
			ServiceName: service,
			MethodName:  method,
			MessageType: 1,
			ClientSeq:   seq,
			ServerSeq:   serverSeq,
		},
		Body:      finalBody,
		AuthToken: token,
	}
	data, err := proto.Marshal(msg)
	if err != nil {
		return 0, nil, err
	}
	return seq, data, nil
}

// removePending drops a pending entry after a timeout so late replies are ignored.
func (c *Client) removePending(seq int64) {
	c.mu.Lock()
	delete(c.pending, seq)
	c.mu.Unlock()
}

// dispatchControl serializes one RPC on the socket (no business pacing) and waits for its reply.
// Control traffic (login, heartbeat, ACE) and business requests share the single in-flight slot;
// control callers simply skip the business pacing delay, so a heartbeat never overlaps with an
// AntiData upload or an in-flight patrol request.
func (c *Client) dispatchControl(service, method string, body []byte, timeout time.Duration) ([]byte, *pb.Meta, error) {
	c.inflightMu.Lock()
	defer c.inflightMu.Unlock()
	seq, frame, err := c.encodeFrame(service, method, body)
	if err != nil {
		return nil, nil, err
	}
	ch := make(chan rpcResult, 1)
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return nil, nil, fmt.Errorf("连接未打开: %s.%s", service, method)
	}
	c.pending[seq] = ch
	c.mu.Unlock()

	c.writeMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	werr := conn.WriteMessage(websocket.BinaryMessage, frame)
	c.writeMu.Unlock()
	if werr != nil {
		c.removePending(seq)
		return nil, nil, fmt.Errorf("发送 %s.%s 失败: %w", service, method, werr)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.body, res.meta, res.err
	case <-timer.C:
		c.removePending(seq)
		return nil, nil, fmt.Errorf("请求超时: %s.%s (seq=%d)", service, method, seq)
	case <-c.done:
		c.removePending(seq)
		return nil, nil, fmt.Errorf("%s.%s 已中断: 连接已关闭", service, method)
	}
}

// Request sends a business RPC through the serialized, jittered business lane.
// Concurrency is limited to one request so bursts from parallel callers reach the gateway
// spaced like real player requests; control traffic (login, heartbeat, ACE) does not wait here.
func (c *Client) Request(service, method string, body []byte) ([]byte, *pb.Meta, error) {
	c.businessMu.Lock()
	defer c.businessMu.Unlock()
	gap := c.cfg.RequestMinGap
	if c.cfg.RequestJitter > 0 {
		gap += time.Duration(mrand.Int64N(int64(c.cfg.RequestJitter) + 1))
	}
	if wait := time.Until(c.lastBusinessSent.Add(gap)); wait > 0 {
		time.Sleep(wait)
	}
	if !c.IsConnected() {
		return nil, nil, fmt.Errorf("连接未就绪: %s.%s", service, method)
	}
	c.lastBusinessSent = time.Now()
	return c.dispatchControl(service, method, body, c.cfg.RPCTimeout)
}

// readLoop decodes inbound frames until the socket fails, then reports the disconnect.
func (c *Client) readLoop(conn *websocket.Conn) {
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			c.handleConnLost(conn, err)
			return
		}
		c.handleFrame(data)
	}
}

// handleConnLost ignores stale sockets and closes the session with a readable reason.
func (c *Client) handleConnLost(conn *websocket.Conn, err error) {
	c.mu.Lock()
	current := c.conn == conn
	c.mu.Unlock()
	if !current {
		return
	}
	reason := fmt.Sprintf("连接关闭: %v", err)
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		reason = fmt.Sprintf("连接关闭 (code=%d %s)", closeErr.Code, closeErr.Text)
	}
	c.closeInternal(reason, false)
}

// handleFrame routes one gatepb.Message as a notification or a correlated response.
func (c *Client) handleFrame(data []byte) {
	var msg pb.Message
	if err := proto.Unmarshal(data, &msg); err != nil {
		c.logger.Warnf("GateMessage 解码失败: %v", err)
		return
	}
	meta := msg.Meta
	if meta == nil {
		return
	}
	c.mu.Lock()
	c.lastInbound = time.Now()
	if meta.ServerSeq > c.serverSeq {
		c.serverSeq = meta.ServerSeq
	}
	c.mu.Unlock()

	switch meta.MessageType {
	case 3:
		c.handleNotify(&msg)
	case 2:
		seq := meta.ClientSeq
		c.mu.Lock()
		ch := c.pending[seq]
		delete(c.pending, seq)
		c.mu.Unlock()
		c.logger.Debugf("<- %s.%s seq=%d err=%d body=%dB", meta.ServiceName, meta.MethodName, seq, meta.ErrorCode, len(msg.Body))
		if ch == nil {
			if meta.ErrorCode != 0 {
				c.logger.Warnf("未匹配的错误回包: %s.%s code=%d %s", meta.ServiceName, meta.MethodName, meta.ErrorCode, meta.ErrorMessage)
			}
			return
		}
		if meta.ErrorCode != 0 {
			ch <- rpcResult{err: fmt.Errorf("%s.%s 错误: code=%d %s", meta.ServiceName, meta.MethodName, meta.ErrorCode, meta.ErrorMessage)}
			return
		}
		ch <- rpcResult{body: append([]byte(nil), msg.Body...), meta: meta}
	}
}

// handleNotify unpacks an EventMessage and updates local state for consumed notifications.
func (c *Client) handleNotify(msg *pb.Message) {
	if len(msg.Body) == 0 {
		return
	}
	var event pb.EventMessage
	if err := proto.Unmarshal(msg.Body, &event); err != nil {
		c.logger.Warnf("EventMessage 解码失败: %v", err)
		return
	}
	kind := event.MessageType
	body := event.Body
	switch {
	case strings.Contains(kind, "Kickout"):
		var notify pb.KickoutNotify
		_ = proto.Unmarshal(body, &notify)
		reason := notify.ReasonMessage
		if reason == "" {
			reason = "未知"
		}
		c.logger.Warnf("被踢下线：%s", reason)
		c.closeInternal("被踢下线："+reason, false)
	case strings.Contains(kind, "LandsNotify"):
		var notify pb.LandsNotify
		if err := proto.Unmarshal(body, &notify); err != nil {
			return
		}
		c.mu.Lock()
		myGid := c.state.GID
		c.mu.Unlock()
		if len(notify.Lands) > 0 && (notify.HostGid == myGid || notify.HostGid == 0) {
			if cb := c.onLands; cb != nil {
				lands := notify.Lands
				go cb(lands)
			}
		}
	case strings.Contains(kind, "ItemNotify"):
		var notify pb.ItemNotify
		if err := proto.Unmarshal(body, &notify); err != nil {
			return
		}
		c.mu.Lock()
		for _, change := range notify.Items {
			if change.Item == nil {
				continue
			}
			id := change.Item.Id
			count := change.Item.Count
			delta := change.Delta
			switch id {
			case 1101:
				if count > 0 {
					c.state.Exp = count
				} else if c.state.Exp+delta >= 0 {
					c.state.Exp += delta
				}
			case 1, 1001:
				if count > 0 {
					c.state.Gold = count
				} else if c.state.Gold+delta >= 0 {
					c.state.Gold += delta
				}
			case 1002:
				c.state.Coupon = max64(0, pickTotal(c.state.Coupon, count, delta))
			case 1004:
				c.state.Diamond = max64(0, pickTotal(c.state.Diamond, count, delta))
			case 1005:
				c.state.GoldBean = max64(0, pickTotal(c.state.GoldBean, count, delta))
			}
		}
		c.mu.Unlock()
	case strings.Contains(kind, "BasicNotify"):
		var notify pb.BasicNotify
		if err := proto.Unmarshal(body, &notify); err != nil || notify.Basic == nil {
			return
		}
		basic := notify.Basic
		// The server now sends partial BasicNotify payloads (for example level/exp only);
		// proto3 scalar fields omitted on the wire decode as zero, so only apply fields that
		// were actually present instead of zeroing the gold balance.
		hasLevel, hasExp, hasGold := basicInfoFieldPresence(body)
		c.mu.Lock()
		oldLevel := c.state.Level
		if hasLevel && basic.Level > 0 {
			c.state.Level = basic.Level
		}
		if hasGold {
			c.state.Gold = max64(0, basic.Gold)
		}
		if hasExp {
			c.state.Exp = max64(0, basic.Exp)
		}
		newLevel := c.state.Level
		c.mu.Unlock()
		if newLevel != oldLevel {
			c.logger.Infof("升级：Lv%d -> Lv%d", oldLevel, newLevel)
		}
		if cb := c.onBasic; cb != nil {
			go cb(basic)
		}
	}
}

// basicInfoFieldPresence reports which profile fields were actually present on the wire in a
// BasicNotify body (outer field 1 = BasicInfo with level=3, exp=4, gold=5).
func basicInfoFieldPresence(body []byte) (hasLevel, hasExp, hasGold bool) {
	b := body
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return
		}
		b = b[n:]
		if typ == protowire.BytesType && num == 1 {
			payload, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return
			}
			for len(payload) > 0 {
				fieldNum, fieldType, fn := protowire.ConsumeTag(payload)
				if fn < 0 {
					return
				}
				payload = payload[fn:]
				fv := protowire.ConsumeFieldValue(fieldNum, fieldType, payload)
				if fv < 0 {
					return
				}
				payload = payload[fv:]
				switch fieldNum {
				case 3:
					hasLevel = true
				case 4:
					hasExp = true
				case 5:
					hasGold = true
				}
			}
			return
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return
		}
		b = b[m:]
	}
	return
}

// ApplyBagBalances initializes currency totals from an ItemService.Bag snapshot: gold
// (item 1/1001), coupon (1002) and gold bean (1005). PlayerLogin only carries gold/exp, so
// those currencies otherwise stay at zero until an ItemNotify delta happens to arrive.
func (c *Client) ApplyBagBalances(bag *pb.ItemBag) {
	if bag == nil {
		return
	}
	var bagGold, bagCoupon, bagGoldBean int64
	var hasCoupon, hasGoldBean bool
	for _, item := range bag.GetItems() {
		if item == nil {
			continue
		}
		switch item.GetId() {
		case 1, 1001:
			if item.GetCount() > bagGold {
				bagGold = item.GetCount()
			}
		case 1002:
			hasCoupon = true
			bagCoupon = item.GetCount()
		case 1005:
			hasGoldBean = true
			bagGoldBean = item.GetCount()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if bagGold > 0 {
		c.state.Gold = bagGold
	}
	if hasCoupon {
		c.state.Coupon = max64(0, bagCoupon)
	}
	if hasGoldBean {
		c.state.GoldBean = max64(0, bagGoldBean)
	}
}

// pickTotal applies a delta only when the notification carries no absolute total.
func pickTotal(current, count, delta int64) int64 {
	if count > 0 {
		return count
	}
	return current + delta
}

// max64 returns the larger of a and b.
func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// wsPingLoop sends a WebSocket protocol-level ping every 15 seconds to keep intermediate NAT
// mappings alive and to give the idle detector a cheap inbound signal (pong). It writes control
// frames only and never blocks the business lane.
func (c *Client) wsPingLoop(conn *websocket.Conn) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		current := c.conn == conn && c.ready
		c.mu.Unlock()
		if !current {
			return
		}
		if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
			c.logger.Debugf("WebSocket ping 失败: %v", err)
			return
		}
	}
}

// heartbeatLoop sends UserService.Heartbeat every interval, syncing server time and versions.
// The gateway can silently stop answering on a half-open socket (no FIN and no Kickout frame),
// so two consecutive heartbeat failures or 80 seconds without any inbound frame force a close;
// the owner's onClose callback then parks the account in waiting_code and asks for a fresh
// login code because QQ login codes expire within a couple of minutes and cannot resume a session.
func (c *Client) heartbeatLoop() {
	ticker := time.NewTicker(c.cfg.HeartbeatInterval)
	defer ticker.Stop()
	misses := 0
	for {
		select {
		case <-c.done:
			return
		case <-ticker.C:
		}
		if !c.IsConnected() {
			return
		}
		c.mu.Lock()
		gid := c.state.GID
		version := c.cfg.ClientVersion
		sinceInbound := time.Since(c.lastInbound)
		c.mu.Unlock()
		if sinceInbound > 80*time.Second {
			c.logger.Warnf("已 %d 秒没有收到网关任何数据，主动断开重连", int(sinceInbound.Seconds()))
			c.closeInternal("连接无响应", false)
			return
		}
		body, _ := proto.Marshal(&pb.HeartbeatRequest{Gid: gid, ClientVersion: version, Field_3: 0})
		replyBody, _, err := c.dispatchControl("gamepb.userpb.UserService", "Heartbeat", body, 20*time.Second)
		if err != nil {
			if !c.IsConnected() {
				return
			}
			misses++
			c.logger.Warnf("心跳失败(%d): %v", misses, err)
			if misses >= 2 {
				c.logger.Warnf("连续 %d 次心跳失败，主动断开重连", misses)
				c.closeInternal("心跳超时，连接无响应", false)
				return
			}
			continue
		}
		misses = 0
		var reply pb.HeartbeatReply
		if proto.Unmarshal(replyBody, &reply) == nil {
			if reply.ServerTime > 0 {
				c.syncServerTime(reply.ServerTime)
			}
			c.adoptServerVersion(reply.VersionInfo, "心跳")
		}
	}
}

// closeInternal closes the socket and done channel exactly once, firing onClose only for
// unexpected drops of an established session.
func (c *Client) closeInternal(reason string, byUser bool) {
	c.mu.Lock()
	if byUser {
		c.closedByUser = true
	}
	conn := c.conn
	wasReady := c.ready
	userClosed := c.closedByUser
	c.ready = false
	c.conn = nil
	c.mu.Unlock()

	c.closeOnce.Do(func() { close(c.done) })
	if conn != nil {
		_ = conn.Close()
	}
	if !byUser && wasReady && !userClosed {
		if cb := c.onClose; cb != nil {
			cb(reason)
		}
	}
}

// Close shuts the session down at the caller's request without firing onClose.
func (c *Client) Close(reason string) {
	c.closeInternal(reason, true)
}

// hexToken returns a short random hex identifier used by callers for task/account ids.
func hexToken(bytesLen int) string {
	buf := make([]byte, bytesLen)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// RandomID exposes a random hex identifier for account/task creation.
func RandomID(bytesLen int) string { return hexToken(bytesLen) }
