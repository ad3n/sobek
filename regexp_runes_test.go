package sobek

import (
	"strconv"
	"strings"
	"testing"
)

func TestRegexpInputWidening(t *testing.T) {
	for _, size := range []int{0, 1, 7, 8, 15, 16, 31, 32, 63, 64, 65, 71, 79, 80, 129, 4097, 16449} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			bytes := make([]byte, size+1)
			units := make(unicodeString, size+1)
			units[0] = 0xfeff
			storage := make([]rune, size+2)
			storage[0], storage[size+1] = -1, -1
			input := regexpInput{runes: storage[1:1]}
			for i := range size {
				bytes[i+1] = byte(i & 0x7f)
				units[i+1] = uint16(199 * i)
			}

			if size >= 5 {
				units[1], units[2], units[3], units[4], units[5] = 0xd800, 0x03a9, 0xdc00, 0xd83d, 0xde00
			}

			input.load(asciiString(string(bytes)[1:]), nil, false)
			for i, got := range input.runes {
				if want := rune(bytes[i+1]); got != want {
					t.Fatalf("ASCII at %d = %x, want %x", i, got, want)
				}
			}

			input.load("", units, false)
			for i, got := range input.runes {
				if want := rune(units[i+1]); got != want {
					t.Fatalf("UTF-16 at %d = %x, want %x", i, got, want)
				}
			}

			if len(input.runes) != size || storage[0] != -1 || storage[size+1] != -1 {
				t.Fatal("conversion wrote outside the destination")
			}
		})
	}
}

func BenchmarkRegexpInputWidening(b *testing.B) {
	for _, size := range []int{16, 36, 63, 64, 65, 128, 256, 1024, 4096} {
		for _, tc := range []struct {
			name  string
			ascii asciiString
			units unicodeString
		}{
			{name: "ASCII", ascii: asciiString(strings.Repeat("a", size))},
			{name: "UTF16", units: make(unicodeString, size+1)},
		} {
			b.Run(tc.name+"/"+strconv.Itoa(size), func(b *testing.B) {
				input := regexpInput{runes: make([]rune, 0, size)}
				b.ReportAllocs()
				for b.Loop() {
					input.load(tc.ascii, tc.units, false)
				}
			})
		}
	}
}

func BenchmarkRegexpTestLongAlternatingInputs(b *testing.B) {
	for _, size := range []int{64, 256, 1024, 4096} {
		for _, tc := range []struct {
			name, yes, no string
		}{
			{name: "ASCII", yes: "a", no: "b"},
			{name: "UTF16", yes: "é", no: "ö"},
		} {
			b.Run(tc.name+"/"+strconv.Itoa(size), func(b *testing.B) {
				r := New()
				pattern, err := r.RunString("/^" + tc.yes + "/")
				if err != nil {
					b.Fatal(err)
				}

				inputs := [2]String{newStringValue(strings.Repeat(tc.yes, size)), newStringValue(strings.Repeat(tc.no, size))}
				call := FunctionCall{This: pattern, Arguments: []Value{inputs[0]}}
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					call.Arguments[0] = inputs[i]
					if got := r.regexpproto_test(call); got != r.toBoolean(i == 0) {
						b.Fatal(got)
					}

					i ^= 1
				}
			})
		}
	}
}
