// Package gateway implements the farm gateway WebSocket session: connecting, PlayerLogin,
// TSDK-encrypted RPC framing with paced business requests, heartbeat, server push handling, and
// ACE anti-cheat keepalive. Every outbound frame is a gatepb.Message whose body is encrypted by
// the account's TSDK runtime and whose auth_token is the one-shot TSDK credential after login or
// a random AceManager-shaped token afterwards.
package gateway

import (
	"strconv"
	"strings"
	"time"

	"qqfarm/internal/logx"
)

// Gateway defaults mirrored from the verified reference client for client 1.18.x.
const (
	DefaultServerURL         = "wss://gate-obt.nqf.qq.com/prod/ws"
	DefaultClientVersion     = "1.18.2.24_20261218"
	DefaultPlatform          = "qq"
	DefaultOS                = "iOS"
	DefaultHeartbeatInterval = 25 * time.Second
	DefaultRPCTimeout        = 20 * time.Second
	// Business RPCs are serialized with a 250 ms baseline gap plus 0-150 ms jitter because the
	// gateway silently blacklists bursty clients, which then time out on RPC and heartbeat alike.
	DefaultRequestMinGap = 250 * time.Millisecond
	DefaultRequestJitter = 150 * time.Millisecond
)

// Config holds per-client connection, pacing, and version settings.
type Config struct {
	ServerURL         string
	ClientVersion     string
	Platform          string
	OS                string
	HeartbeatInterval time.Duration
	RPCTimeout        time.Duration
	RequestMinGap     time.Duration
	RequestJitter     time.Duration
	Logger            *logx.Logger
	// DisableHeartbeat and DisableAce exist for diagnostic probes that isolate which loop
	// triggers a gateway behavior; production sessions leave both enabled.
	DisableHeartbeat bool
	DisableAce       bool
}

// Normalized fills zero values with the verified defaults.
func (c Config) Normalized() Config {
	if c.ServerURL == "" {
		c.ServerURL = DefaultServerURL
	}
	if c.ClientVersion == "" {
		c.ClientVersion = DefaultClientVersion
	}
	if c.Platform == "" {
		c.Platform = DefaultPlatform
	}
	if c.OS == "" {
		c.OS = DefaultOS
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if c.RPCTimeout <= 0 {
		c.RPCTimeout = DefaultRPCTimeout
	}
	if c.RequestMinGap <= 0 {
		c.RequestMinGap = DefaultRequestMinGap
	}
	if c.RequestJitter < 0 {
		c.RequestJitter = DefaultRequestJitter
	}
	if c.Logger == nil {
		c.Logger = logx.New("network")
	}
	return c
}

// parsedVersion is a client version such as "1.18.0.6_20261201" split for ordering.
type parsedVersion struct {
	parts []int
	date  int
}

// parseClientVersion returns ok=false when value does not follow the advertised version format.
func parseClientVersion(value string) (parsedVersion, bool) {
	value = strings.TrimSpace(value)
	idx := strings.LastIndex(value, "_")
	if idx <= 0 || idx == len(value)-1 {
		return parsedVersion{}, false
	}
	datePart := value[idx+1:]
	if len(datePart) != 8 {
		return parsedVersion{}, false
	}
	date, err := strconv.Atoi(datePart)
	if err != nil {
		return parsedVersion{}, false
	}
	dotParts := strings.Split(value[:idx], ".")
	if len(dotParts) < 3 || len(dotParts) > 5 {
		return parsedVersion{}, false
	}
	parts := make([]int, len(dotParts))
	for i, p := range dotParts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return parsedVersion{}, false
		}
		parts[i] = n
	}
	return parsedVersion{parts: parts, date: date}, true
}

// compareVersions orders two parsed versions by build date first and dotted parts second.
func compareVersions(a, b parsedVersion) int {
	if a.date != b.date {
		if a.date < b.date {
			return -1
		}
		return 1
	}
	width := len(a.parts)
	if len(b.parts) > width {
		width = len(b.parts)
	}
	for i := 0; i < width; i++ {
		var av, bv int
		if i < len(a.parts) {
			av = a.parts[i]
		}
		if i < len(b.parts) {
			bv = b.parts[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}
