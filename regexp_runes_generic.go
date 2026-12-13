//go:build !amd64 || purego

package sobek

func widenRegexpASCII([]rune, asciiString) int {
	return 0
}

func widenRegexpUTF16([]rune, []uint16) int {
	return 0
}
