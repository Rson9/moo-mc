package wecom

import (
	"testing"

	"github.com/minorcell/moo-mc/agent-go/internal/maprender"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

func TestCryptRoundTrip(t *testing.T) {
	// 43-char base64 AES key (decodes to 32 bytes when padded with '=')
	aesKey := "jWmYm7qr5nMoAUwZRjGtBxmz3KA1tkAj3ykkR6q2B2C"
	c, err := NewCrypt("mytoken", aesKey, "ww1234567890abcdef")
	if err != nil {
		t.Fatalf("NewCrypt failed: %v", err)
	}
	orig := `<xml><FromUserName><![CDATA[minorcell]]></FromUserName><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[在干嘛]]></Content></xml>`
	enc, err := c.Encrypt([]byte(orig))
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}
	sig := c.Signature("1700000000", "nonce123", enc)
	if !c.Verify(sig, "1700000000", "nonce123", enc) {
		t.Fatal("Verify failed on valid signature")
	}
	dec, err := c.Decrypt(enc)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}
	if string(dec) != orig {
		t.Fatalf("round-trip mismatch: got %q, want %q", string(dec), orig)
	}
}

func TestRenderMinimapPNG(t *testing.T) {
	w := world.New()
	w.SetPos(304.5, 66.0, -468.5, 90, 0, true)
	pngBytes, err := maprender.RenderMinimapPNG(w)
	if err != nil {
		t.Fatalf("RenderMinimapPNG failed: %v", err)
	}
	if len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
		t.Fatalf("invalid PNG output (len=%d)", len(pngBytes))
	}
}
