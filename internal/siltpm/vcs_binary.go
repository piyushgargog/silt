package siltpm

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"fmt"
	"strings"
)

// Git's default object format uses the SHA-1 of a typed blob. Silt's object
// store continues to use SHA-256. Absent paths use the all-zero Git ID.
func gitBlobID(data []byte, exists bool) string {
	if !exists {
		return strings.Repeat("0", 40)
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// A literal block contains zlib bytes in Git's base85 alphabet, up to
// 52 input bytes per line. A second block allows git apply --reverse.
func gitLiteral(out *strings.Builder, data []byte) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&()*+-;<=>?@^_`{|}~"
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	zw.Write(data)
	zw.Close()
	fmt.Fprintf(out, "literal %d\n", len(data))
	for buf.Len() > 0 {
		line := buf.Next(52)
		out.WriteByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"[len(line)-1])
		for len(line) > 0 {
			var word uint32
			n := min(4, len(line))
			for i, b := range line[:n] {
				word |= uint32(b) << (24 - 8*i)
			}
			line = line[n:]
			var digits [5]byte
			for i := 4; i >= 0; i-- {
				digits[i] = alphabet[word%85]
				word /= 85
			}
			out.Write(digits[:])
		}
		out.WriteByte('\n')
	}
	out.WriteByte('\n')
}
