package server

import (
	"strings"

	"qqfarm/internal/logx"
)

// isNoisyLog reports whether a log entry is implementation-level noise that should stay out of
// the web console. Debug traces, TSDK runtime warnings, and probe/connection setup chatter are
// only useful in container logs; the console should show what the bot actually did.
func isNoisyLog(entry logx.Entry) bool {
	if entry.Level == "debug" {
		return true
	}
	switch entry.Tag {
	case "tsdk", "probe":
		return true
	}
	if entry.Tag == "network" && entry.Level == "info" {
		msg := entry.Message
		if strings.HasPrefix(msg, "连接网关 ") || strings.HasPrefix(msg, "ACE ") {
			return true
		}
	}
	return false
}
