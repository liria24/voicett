//go:build ignore

// Command gen_tld_table downloads (or reads) the official IANA Root Zone TLD list
// and generates internal/speech/tld_table.go containing length-packed, sorted
// read-only string constants (.rodata, zero heap allocations, zero init work).
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	defaultIANAURL = "https://data.iana.org/TLD/tlds-alpha-by-domain.txt"
	maxIANASourceB = 4 << 20 // 4 MiB defensive cap for IANA TLD download
)

// bareExcludedTLDs lists IANA ASCII TLDs that frequently collide with common file extensions,
// programming properties/methods, or 2-letter English function words. These TLDs are excluded
// ONLY for standalone schemeless domains (no "www." prefix and no /path, ?query, #fragment).
var bareExcludedTLDs = []string{
	// Common file extensions colliding with IANA TLDs.
	"cc", "java", "map", "md", "ml", "mov", "pl", "pm", "properties", "ps", "pub", "py", "rs", "sh", "so", "zip",
	// Programming properties / methods / keywords colliding with gTLDs.
	"bar", "call", "data", "foo", "free", "id", "name", "new", "now", "one", "open", "play", "plus", "read", "run", "save", "top", "zero",
	// 2-letter English function words / abbreviations colliding with ccTLDs.
	"al", "am", "as", "at", "be", "by", "do", "eg", "et", "in", "is", "it", "my", "no", "re", "st", "to", "us",
}

func main() {
	input := flag.String("input", defaultIANAURL, "IANA TLD list URL or local file path")
	output := flag.String("output", "tld_table.go", "output Go source file path")
	flag.Parse()

	raw, err := readSource(*input)
	if err != nil {
		fatalf("read source %q: %v", *input, err)
	}

	versionLine, asciiTLDs, punycodeSuffixes, idnTLDs, err := parseIANATLDList(raw)
	if err != nil {
		fatalf("parse IANA TLD list: %v", err)
	}

	asciiSet := make(map[string]struct{}, len(asciiTLDs))
	for _, t := range asciiTLDs {
		asciiSet[t] = struct{}{}
	}
	slices.Sort(bareExcludedTLDs)
	bareExcludedTLDs = slices.Compact(bareExcludedTLDs)
	for _, ex := range bareExcludedTLDs {
		if _, ok := asciiSet[ex]; !ok {
			fatalf("bareExcludedTLDs entry %q is not a known IANA ASCII TLD", ex)
		}
	}

	src, err := generateSource(versionLine, asciiTLDs, punycodeSuffixes, idnTLDs, bareExcludedTLDs)
	if err != nil {
		fatalf("generate source: %v", err)
	}
	if err := os.WriteFile(*output, src, 0o644); err != nil {
		fatalf("write %q: %v", *output, err)
	}
	fmt.Fprintf(os.Stderr, "generated %s: %d ASCII TLDs, %d IDN TLDs, %d bare-excluded TLDs (%s)\n",
		*output, len(asciiTLDs), len(idnTLDs), len(bareExcludedTLDs), versionLine)
}

func fatalf(formatStr string, args ...any) {
	fmt.Fprintf(os.Stderr, "gen_tld_table: "+formatStr+"\n", args...)
	os.Exit(1)
}

func readSource(src string) ([]byte, error) {
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected HTTP status %s", resp.Status)
		}
		return io.ReadAll(io.LimitReader(resp.Body, maxIANASourceB))
	}
	return os.ReadFile(src)
}

func parseIANATLDList(raw []byte) (versionLine string, asciiTLDs, punycodeSuffixes, idnTLDs []string, err error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if versionLine == "" {
				versionLine = strings.TrimSpace(strings.TrimPrefix(line, "#"))
			}
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "xn--") {
			suffix := lower[4:]
			if suffix == "" {
				return "", nil, nil, nil, errors.New("empty punycode suffix in xn-- entry")
			}
			decoded, dErr := decodePunycode(suffix)
			if dErr != nil {
				return "", nil, nil, nil, fmt.Errorf("decode punycode %q: %w", lower, dErr)
			}
			decoded = strings.ToLower(decoded)
			punycodeSuffixes = append(punycodeSuffixes, suffix)
			idnTLDs = append(idnTLDs, decoded)
			continue
		}
		for i := 0; i < len(lower); i++ {
			if lower[i] < 'a' || lower[i] > 'z' {
				return "", nil, nil, nil, fmt.Errorf("unexpected character in ASCII TLD %q", lower)
			}
		}
		asciiTLDs = append(asciiTLDs, lower)
	}
	if err := sc.Err(); err != nil {
		return "", nil, nil, nil, err
	}
	if len(asciiTLDs) < 1000 || len(idnTLDs) < 100 {
		return "", nil, nil, nil, fmt.Errorf("unexpectedly small TLD list: ascii=%d idn=%d", len(asciiTLDs), len(idnTLDs))
	}
	return versionLine, asciiTLDs, punycodeSuffixes, idnTLDs, nil
}

// decodePunycode implements RFC 3492 Section 6.2 decoding (without "xn--" prefix) with §6.4 overflow guards.
func decodePunycode(encoded string) (string, error) {
	const (
		base        = 36
		tMin        = 1
		tMax        = 26
		skew        = 38
		damp        = 700
		initialBias = 72
		initialN    = 128
	)

	adapt := func(delta, numPoints int, firstTime bool) int {
		if firstTime {
			delta /= damp
		} else {
			delta /= 2
		}
		delta += delta / numPoints
		k := 0
		for delta > ((base-tMin)*tMax)/2 {
			delta /= base - tMin
			k += base
		}
		return k + (base-tMin+1)*delta/(delta+skew)
	}

	var output []rune
	idx := strings.LastIndexByte(encoded, '-')
	pos := 0
	if idx >= 0 {
		for j := 0; j < idx; j++ {
			b := encoded[j]
			if b >= 0x80 {
				return "", errors.New("non-ASCII basic code point")
			}
			output = append(output, rune(b))
		}
		pos = idx + 1
	}

	n := initialN
	i := 0
	bias := initialBias
	for pos < len(encoded) {
		oldi := i
		w := 1
		for k := base; ; k += base {
			if pos >= len(encoded) {
				return "", errors.New("unexpected end of punycode input")
			}
			b := encoded[pos]
			pos++
			var digit int
			switch {
			case b >= 'a' && b <= 'z':
				digit = int(b - 'a')
			case b >= 'A' && b <= 'Z':
				digit = int(b - 'A')
			case b >= '0' && b <= '9':
				digit = int(b-'0') + 26
			default:
				return "", fmt.Errorf("invalid punycode digit %q", b)
			}
			if digit > (math.MaxInt-i)/w {
				return "", errors.New("punycode integer overflow")
			}
			i += digit * w
			t := k - bias
			if t < tMin {
				t = tMin
			} else if t > tMax {
				t = tMax
			}
			if digit < t {
				break
			}
			if w > math.MaxInt/(base-t) {
				return "", errors.New("punycode weight overflow")
			}
			w *= base - t
		}
		outLen := len(output) + 1
		bias = adapt(i-oldi, outLen, oldi == 0)
		inc := i / outLen
		if inc > unicode.MaxRune-n {
			return "", errors.New("punycode rune overflow")
		}
		n += inc
		i %= outLen
		if !utf8.ValidRune(rune(n)) {
			return "", fmt.Errorf("invalid decoded rune U+%X", n)
		}
		output = append(output, 0)
		copy(output[i+1:], output[i:])
		output[i] = rune(n)
		i++
	}
	return string(output), nil
}

func packByByteLen(items []string) (buckets []string, minLen, maxLen int) {
	byLen := make(map[int][]string)
	for _, s := range items {
		l := len(s)
		if minLen == 0 || l < minLen {
			minLen = l
		}
		if l > maxLen {
			maxLen = l
		}
		byLen[l] = append(byLen[l], s)
	}
	buckets = make([]string, maxLen+1)
	for l, list := range byLen {
		slices.Sort(list)
		list = slices.Compact(list)
		buckets[l] = strings.Join(list, "")
	}
	return buckets, minLen, maxLen
}

func generateSource(versionLine string, asciiTLDs, punycodeSuffixes, idnTLDs, bareExcluded []string) ([]byte, error) {
	asciiBuckets, _, maxASCIILen := packByByteLen(asciiTLDs)
	punyBuckets, minPunyLen, maxPunyLen := packByByteLen(punycodeSuffixes)
	idnBuckets, _, maxIDNBytes := packByByteLen(idnTLDs)
	exclBuckets, _, maxExclLen := packByByteLen(bareExcluded)

	maxIDNRunes := 0
	var idnFirstASCIIMask uint32
	for _, s := range idnTLDs {
		if rc := utf8.RuneCountInString(s); rc > maxIDNRunes {
			maxIDNRunes = rc
		}
		r, _ := utf8.DecodeRuneInString(s)
		if r < utf8.RuneSelf {
			lr := unicode.ToLower(r)
			if lr >= 'a' && lr <= 'z' {
				idnFirstASCIIMask |= 1 << uint(lr-'a')
			}
		}
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "// Code generated by gen_tld_table.go from IANA Root Zone TLD list (%s); DO NOT EDIT.\n", versionLine)
	buf.WriteString("//go:generate go run gen_tld_table.go\n\n")
	buf.WriteString("package speech\n\n")
	fmt.Fprintf(&buf, "const (\n")
	fmt.Fprintf(&buf, "\tmaxASCIITLDLen             = %d\n", maxASCIILen)
	fmt.Fprintf(&buf, "\tminPunycodeTLDSuffixLen    = %d\n", minPunyLen)
	fmt.Fprintf(&buf, "\tmaxPunycodeTLDSuffixLen    = %d\n", maxPunyLen)
	fmt.Fprintf(&buf, "\tmaxIDNTLDBytes             = %d\n", maxIDNBytes)
	fmt.Fprintf(&buf, "\tmaxIDNTLDRunes             = %d\n", maxIDNRunes)
	fmt.Fprintf(&buf, "\tmaxBareExcludedTLDLen      = %d\n", maxExclLen)
	fmt.Fprintf(&buf, "\tidnFirstASCIILetterMask    = uint32(0x%08x)\n", idnFirstASCIIMask)
	fmt.Fprintf(&buf, ")\n\n")

	writeTableFunc(&buf, "asciiTLDBucket", "returns length-packed sorted IANA ASCII TLDs (.rodata, zero .data/heap).", asciiBuckets)
	writeTableFunc(&buf, "punycodeTLDBucket", "returns length-packed sorted IANA IDN Punycode suffixes without \"xn--\" (.rodata, zero .data/heap).", punyBuckets)
	writeTableFunc(&buf, "idnTLDBucket", "returns UTF-8 byte-length-packed sorted IANA IDN TLDs (.rodata, zero .data/heap).", idnBuckets)
	writeTableFunc(&buf, "bareExcludedTLDBucket", "returns length-packed sorted TLDs excluded for standalone schemeless domains without www/path/query/fragment.", exclBuckets)

	return format.Source(buf.Bytes())
}

func writeTableFunc(buf *bytes.Buffer, name, comment string, buckets []string) {
	fmt.Fprintf(buf, "// %s %s\n", name, comment)
	fmt.Fprintf(buf, "func %s(n int) string {\n", name)
	buf.WriteString("\tswitch n {\n")
	for i, s := range buckets {
		if s == "" {
			continue
		}
		fmt.Fprintf(buf, "\tcase %d:\n\t\treturn %q\n", i, s)
	}
	buf.WriteString("\tdefault:\n\t\treturn \"\"\n\t}\n}\n\n")
}
