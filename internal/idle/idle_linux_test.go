//go:build linux

package idle

import (
	"encoding/base64"
	"testing"
	"unicode/utf16"
)

func TestEncodePS(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(encodePS("a\r\nb"))
	if err != nil || len(raw)%2 != 0 {
		t.Fatal(err, len(raw))
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != "a\nb" {
		t.Fatalf("%q", got)
	}
}
