package farm

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"qqfarm/internal/gateway"
	"qqfarm/internal/pb"
)

// GiftCodeService hosts 口令码兑换 (设置 → 口令码兑换). The request body is simply
// RedeemGiftCodeRequest{code = 1}; failures come back as gateway error codes (for example
// 1048002 礼包码无效或不存在). The successful reply schema has not been captured, so the
// reply decoder accepts repeated corepb.Item entries and printable text and never fails the
// redemption just because the reward payload looks unexpected.
const GiftCodeService = "gamepb.giftcode.GiftCodeService"

const giftCodeMaxLength = 64

// GiftCodeReward is one reward entry decoded from a successful redemption reply.
type GiftCodeReward struct {
	ID    int64  `json:"id"`
	Count int64  `json:"count"`
	Name  string `json:"name,omitempty"`
}

// GiftCodeResult is the outcome of one RedeemGiftCode call.
type GiftCodeResult struct {
	Code     string           `json:"code"`
	Message  string           `json:"message"`
	Rewards  []GiftCodeReward `json:"rewards,omitempty"`
	RawBytes int              `json:"rawBytes,omitempty"`
}

// RedeemGiftCode redeems one case-sensitive gift code on the given live connection.
func RedeemGiftCode(c *gateway.Client, rawCode string) (*GiftCodeResult, error) {
	code := normalizeGiftCode(rawCode)
	if code == "" {
		return nil, fmt.Errorf("请输入口令码")
	}
	if utf8.RuneCountInString(code) > giftCodeMaxLength {
		return nil, fmt.Errorf("口令码超过 %d 位", giftCodeMaxLength)
	}
	body := protowire.AppendTag(nil, 1, protowire.BytesType)
	body = protowire.AppendString(body, code)
	replyBody, _, err := c.Request(GiftCodeService, "RedeemGiftCode", body)
	if err != nil {
		return nil, fmt.Errorf("%s", giftCodeErrorMessage(err))
	}
	rewards, message := decodeGiftCodeReply(replyBody)
	if message == "" {
		if len(rewards) > 0 {
			message = "兑换成功"
		} else {
			message = "兑换成功，请留意背包或邮箱"
		}
	}
	return &GiftCodeResult{Code: code, Message: message, Rewards: rewards, RawBytes: len(replyBody)}, nil
}

// normalizeGiftCode trims surrounding whitespace and full-width/zero-width spaces while
// preserving the case and interior text the server matches against.
func normalizeGiftCode(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch r {
		case '\u3000', '\u00a0', '\u200b', '\u200c', '\u200d', '\ufeff':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// giftCodeErrorMessage strips the gateway method/code prefix from an RPC error, returning the
// server's Chinese detail when available.
func giftCodeErrorMessage(err error) string {
	msg := strings.TrimSpace(err.Error())
	if idx := strings.Index(msg, " 错误: code="); idx >= 0 {
		afterCode := msg[idx+len(" 错误: code="):]
		if sp := strings.IndexByte(afterCode, ' '); sp >= 0 {
			if detail := strings.TrimSpace(afterCode[sp+1:]); detail != "" {
				return detail
			}
		}
	}
	if strings.Contains(msg, "code=1048002") {
		return "礼包码无效或不存在"
	}
	return msg
}

// decodeGiftCodeReply extracts reward items and optional text from an unknown success payload.
func decodeGiftCodeReply(body []byte) ([]GiftCodeReward, string) {
	if len(body) == 0 {
		return nil, ""
	}
	var rewards []GiftCodeReward
	message := ""
	b := body
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if typ == protowire.BytesType {
			chunk, m := protowire.ConsumeBytes(b)
			if m < 0 {
				break
			}
			b = b[m:]
			if matched := decodeGiftCodeRewardChunk(chunk); len(matched) > 0 {
				rewards = append(rewards, matched...)
				continue
			}
			if message == "" {
				message = printableGiftCodeText(chunk)
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	return rewards, message
}

// decodeGiftCodeRewardChunk tries to decode chunk as corepb.Item, then scans one nested level
// for repeated Item sub-messages (covers both flat and wrapper reply layouts).
func decodeGiftCodeRewardChunk(chunk []byte) []GiftCodeReward {
	if len(chunk) == 0 {
		return nil
	}
	var item pb.Item
	if proto.Unmarshal(chunk, &item) == nil && item.GetId() > 0 && item.GetCount() > 0 {
		return []GiftCodeReward{{ID: item.GetId(), Count: item.GetCount()}}
	}
	var out []GiftCodeReward
	b := chunk
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if typ == protowire.BytesType {
			sub, m := protowire.ConsumeBytes(b)
			if m < 0 {
				break
			}
			b = b[m:]
			var subItem pb.Item
			if proto.Unmarshal(sub, &subItem) == nil && subItem.GetId() > 0 && subItem.GetCount() > 0 {
				out = append(out, GiftCodeReward{ID: subItem.GetId(), Count: subItem.GetCount()})
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	return out
}

// printableGiftCodeText returns short control-free UTF-8 text, or "" for binary payloads.
func printableGiftCodeText(chunk []byte) string {
	if len(chunk) == 0 || len(chunk) > 600 || !utf8.Valid(chunk) {
		return ""
	}
	text := strings.TrimSpace(string(chunk))
	if text == "" || utf8.RuneCountInString(text) > 200 {
		return ""
	}
	for _, r := range text {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) {
			return ""
		}
	}
	return text
}
