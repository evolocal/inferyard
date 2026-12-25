package kubai

import (
	"math"
	"strconv"
	"strings"
)

var pathArgCount = map[byte]int{
	'm': 2, 'l': 2, 'h': 1, 'v': 1,
	'c': 6, 's': 4, 'q': 4, 't': 2, 'a': 7, 'z': 0,
}

type pathScaler struct {
	kx, ky, ox, oy float64
}

func (s pathScaler) x(v float64, rel bool) float64 {
	if rel {
		return v * s.kx
	}
	return s.ox + (v-s.ox)*s.kx
}

func (s pathScaler) y(v float64, rel bool) float64 {
	if rel {
		return v * s.ky
	}
	return s.oy + (v-s.oy)*s.ky
}

// scalePathData rescales SVG path coordinates about (ox, oy) by (kx, ky),
// matching upstream Kubai scalePath so stroke width stays constant during gx/gy bends.
func scalePathData(d string, kx, ky, ox, oy float64) string {
	toks := tokenizeSVGPath(d)
	scaler := pathScaler{kx: kx, ky: ky, ox: ox, oy: oy}
	var b strings.Builder
	b.Grow(len(d) + 16)
	var cmd byte
	for i := 0; i < len(toks); {
		if len(toks[i]) == 1 && isASCIILetter(toks[i][0]) {
			cmd = toks[i][0]
			i++
			b.WriteByte(cmd)
			continue
		}
		lower := lowerByte(cmd)
		n := pathArgCount[lower]
		if n == 0 || i+n > len(toks) {
			break
		}
		writeScaledCommand(&b, lower, cmd == lower, toks[i:i+n], scaler)
		i += n
	}
	return b.String()
}

func writeScaledCommand(b *strings.Builder, lower byte, rel bool, args []string, sc pathScaler) {
	var nums [7]float64
	for j, a := range args {
		nums[j], _ = strconv.ParseFloat(a, 64)
	}
	if b.Len() > 0 && !isASCIILetter(b.String()[b.Len()-1]) {
		b.WriteByte(' ')
	}
	switch lower {
	case 'h':
		writePathNum(b, sc.x(nums[0], rel))
	case 'v':
		writePathNum(b, sc.y(nums[0], rel))
	case 'a':
		writeScaledArc(b, nums, rel, sc)
	default:
		writeScaledPairs(b, nums[:len(args)], rel, sc)
	}
}

func writeScaledArc(b *strings.Builder, nums [7]float64, rel bool, sc pathScaler) {
	sweep := nums[4]
	if sc.kx*sc.ky < 0 {
		sweep = 1 - sweep
	}
	vals := [7]float64{
		math.Abs(nums[0] * sc.kx),
		math.Abs(nums[1] * sc.ky),
		nums[2], nums[3], sweep,
		sc.x(nums[5], rel), sc.y(nums[6], rel),
	}
	for j, v := range vals {
		if j > 0 {
			b.WriteByte(' ')
		}
		writePathNum(b, v)
	}
}

func writeScaledPairs(b *strings.Builder, nums []float64, rel bool, sc pathScaler) {
	for j, v := range nums {
		if j > 0 {
			b.WriteByte(' ')
		}
		if j%2 == 1 {
			writePathNum(b, sc.y(v, rel))
		} else {
			writePathNum(b, sc.x(v, rel))
		}
	}
}

func tokenizeSVGPath(d string) []string {
	var toks []string
	for i := 0; i < len(d); {
		ch := d[i]
		if isASCIILetter(ch) {
			toks = append(toks, d[i:i+1])
			i++
			continue
		}
		if isNumberStart(ch) {
			next := scanSVGNumber(d, i)
			toks = append(toks, d[i:next])
			i = next
			continue
		}
		i++
	}
	return toks
}

func isNumberStart(ch byte) bool {
	return ch == '-' || ch == '+' || ch == '.' || (ch >= '0' && ch <= '9')
}

func scanSVGNumber(d string, start int) int {
	i := start
	if d[i] == '-' || d[i] == '+' {
		i++
	}
	seenDot := false
	for i < len(d) {
		c := d[i]
		if c >= '0' && c <= '9' {
			i++
			continue
		}
		if c == '.' && !seenDot {
			seenDot = true
			i++
			continue
		}
		if (c == 'e' || c == 'E') && i+1 < len(d) {
			i = scanSVGExponent(d, i+1)
			break
		}
		break
	}
	return i
}

func scanSVGExponent(d string, i int) int {
	if i < len(d) && (d[i] == '-' || d[i] == '+') {
		i++
	}
	for i < len(d) && d[i] >= '0' && d[i] <= '9' {
		i++
	}
	return i
}

func writePathNum(b *strings.Builder, v float64) {
	v = math.Round(v*1000) / 1000
	if v == 0 {
		v = 0
	}
	b.WriteString(strconv.FormatFloat(v, 'f', -1, 64))
}

func isASCIILetter(c byte) bool { return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') }
func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
