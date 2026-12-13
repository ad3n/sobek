//go:build !purego

package sobek

const regexpWidenBlockSize = 16384

//go:noescape
func widenASCIIToRunesAMD64(dst *rune, src string)

//go:noescape
func widenUTF16ToRunesAMD64(dst *rune, src *uint16, n int)

func widenRegexpASCII(dst []rune, src asciiString) int {
	n := min(len(dst), len(src)) &^ 15
	for start := 0; start < n; {
		size := min(n-start, regexpWidenBlockSize)
		widenASCIIToRunesAMD64(&dst[start], string(src[start:start+size]))
		start += size
	}

	return n
}

func widenRegexpUTF16(dst []rune, src []uint16) int {
	n := min(len(dst), len(src)) &^ 7
	for start := 0; start < n; {
		size := min(n-start, regexpWidenBlockSize)
		widenUTF16ToRunesAMD64(&dst[start], &src[start], size)
		start += size
	}

	return n
}
