package farm

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// giftItemWire builds a minimal corepb.Item payload with id and count.
func giftItemWire(id, count uint64) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, id)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, count)
	return b
}

// TestDecodeGiftCodeReply verifies both flat repeated-Item and text reply heuristics.
func TestDecodeGiftCodeReply(t *testing.T) {
	var body []byte
	for _, payload := range [][]byte{giftItemWire(1002, 50), giftItemWire(80001, 2)} {
		body = protowire.AppendTag(body, 1, protowire.BytesType)
		body = protowire.AppendBytes(body, payload)
	}
	rewards, msg := decodeGiftCodeReply(body)
	if len(rewards) != 2 || rewards[0].ID != 1002 || rewards[0].Count != 50 || rewards[1].ID != 80001 || rewards[1].Count != 2 {
		t.Fatalf("unexpected rewards: %+v", rewards)
	}
	if msg != "" {
		t.Fatalf("unexpected text message: %q", msg)
	}

	// A nested wrapper message with repeated Item children is also decoded.
	var nested []byte
	nested = protowire.AppendTag(nested, 1, protowire.BytesType)
	nested = protowire.AppendBytes(nested, giftItemWire(20017, 12))
	var wrapped []byte
	wrapped = protowire.AppendTag(wrapped, 1, protowire.BytesType)
	wrapped = protowire.AppendBytes(wrapped, nested)
	rewards, _ = decodeGiftCodeReply(wrapped)
	if len(rewards) != 1 || rewards[0].ID != 20017 || rewards[0].Count != 12 {
		t.Fatalf("unexpected nested rewards: %+v", rewards)
	}

	// A text-only field is returned as the message.
	var textBody []byte
	textBody = protowire.AppendTag(textBody, 2, protowire.BytesType)
	textBody = protowire.AppendString(textBody, "兑换成功")
	rewards, msg = decodeGiftCodeReply(textBody)
	if len(rewards) != 0 || msg != "兑换成功" {
		t.Fatalf("unexpected text reply: rewards=%+v msg=%q", rewards, msg)
	}
}

// TestNormalizeGiftCode trims full-width and zero-width spaces without altering content.
func TestNormalizeGiftCode(t *testing.T) {
	if got := normalizeGiftCode("　 开饭了老友\u200b "); got != "开饭了老友" {
		t.Fatalf("normalizeGiftCode = %q", got)
	}
}
