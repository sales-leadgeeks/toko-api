package payment

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProofType(t *testing.T) {
	for name, tc := range map[string]struct {
		content, want string
		ok            bool
	}{
		"jpeg":            {"\xff\xd8\xff\xe0 photo", "image/jpeg", true},
		"png":             {"\x89PNG\r\n\x1a\n....", "image/png", true},
		"webp":            {"RIFF\x00\x00\x00\x00WEBPVP8 ", "image/webp", true},
		"gif":             {"GIF89a....", "image/gif", true},
		"pdf":             {"%PDF-1.7 ....", "application/pdf", true},
		"heic":            {"\x00\x00\x00\x18ftypheic\x00\x00\x00\x00", "image/heic", true},
		"video":           {"\x00\x00\x00\x18ftypisom\x00\x00\x00\x00", "application/octet-stream", false},
		"page":            {"<html><script>alert(1)</script>", "application/octet-stream", false},
		"vector graphics": {`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "application/octet-stream", false},
		"program":         {"\x7fELF", "application/octet-stream", false},
		"nothing":         {"", "application/octet-stream", false},
	} {
		got, ok := proofType([]byte(tc.content))
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.ok, ok, name)
	}
}

func TestCleanFilename(t *testing.T) {
	for name, want := range map[string]string{
		"bukti transfer.jpg":       "bukti transfer.jpg",
		"../../etc/passwd":         "passwd",
		`C:\Users\a\bukti.png`:     "bukti.png",
		"a\r\nSet-Cookie: x=1.pdf": "aSet-Cookie: x=1.pdf",
		"":                         "proof",
		"/":                        "proof",
		"..":                       "proof",
		"\xff.png":                 ".png",
		strings.Repeat("é", 300):   strings.Repeat("é", proofMaxNameLen),
	} {
		require.Equal(t, want, cleanFilename(name), "%q", name)
	}
}
