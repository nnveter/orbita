package main

// A small QR code encoder for the two-factor setup: byte mode, error
// correction level M, versions 1–10 (up to 213 bytes), drawn as SVG.

import (
	"errors"
	"fmt"
	"strings"
)

// qrBlocks per version at level M: EC codewords per block and the blocks of
// the two groups (count, data codewords).
var qrBlocks = [11]struct{ ec, n1, d1, n2, d2 int }{
	{}, {10, 1, 16, 0, 0}, {16, 1, 28, 0, 0}, {26, 1, 44, 0, 0}, {18, 2, 32, 0, 0}, {24, 2, 43, 0, 0},
	{16, 4, 27, 0, 0}, {18, 4, 31, 0, 0}, {22, 2, 38, 2, 39}, {22, 3, 36, 2, 37}, {26, 4, 43, 1, 44},
}

var qrAlign = [11][]int{{}, {}, {6, 18}, {6, 22}, {6, 26}, {6, 30}, {6, 34}, {6, 22, 38}, {6, 24, 42}, {6, 26, 46}, {6, 28, 50}}

type qrCode struct {
	size     int
	modules  [][]bool
	function [][]bool
}

func (q *qrCode) set(x, y int, dark bool) {
	q.modules[y][x] = dark
	q.function[y][x] = true
}

// qrMatrix encodes text; true is a dark module.
func qrMatrix(text string) ([][]bool, error) {
	data := []byte(text)
	version := 0
	for v := 1; v <= 10; v++ {
		b := qrBlocks[v]
		capacity := (b.n1*b.d1 + b.n2*b.d2) * 8
		cc := 8
		if v >= 10 {
			cc = 16
		}
		if 4+cc+8*len(data) <= capacity {
			version = v
			break
		}
	}
	if version == 0 {
		return nil, errors.New("слишком длинный текст для QR-кода")
	}
	b := qrBlocks[version]
	capacity := b.n1*b.d1 + b.n2*b.d2

	// Bits: mode, length, bytes, terminator, padding.
	var bits []bool
	put := func(v, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, v>>i&1 == 1)
		}
	}
	put(4, 4)
	if version >= 10 {
		put(len(data), 16)
	} else {
		put(len(data), 8)
	}
	for _, c := range data {
		put(int(c), 8)
	}
	put(0, min(4, capacity*8-len(bits)))
	for len(bits)%8 != 0 {
		bits = append(bits, false)
	}
	codewords := make([]byte, 0, capacity)
	for i := 0; i < len(bits); i += 8 {
		var c byte
		for j := 0; j < 8; j++ {
			if bits[i+j] {
				c |= 1 << (7 - j)
			}
		}
		codewords = append(codewords, c)
	}
	for pad := byte(0xEC); len(codewords) < capacity; pad ^= 0xEC ^ 0x11 {
		codewords = append(codewords, pad)
	}

	// Blocks with error correction, interleaved.
	divisor := rsDivisor(b.ec)
	var blocks, ecs [][]byte
	k := 0
	for i := 0; i < b.n1+b.n2; i++ {
		n := b.d1
		if i >= b.n1 {
			n = b.d2
		}
		blk := codewords[k : k+n]
		k += n
		blocks = append(blocks, blk)
		ecs = append(ecs, rsRemainder(blk, divisor))
	}
	var all []byte
	for i := 0; i < max(b.d1, b.d2); i++ {
		for _, blk := range blocks {
			if i < len(blk) {
				all = append(all, blk[i])
			}
		}
	}
	for i := 0; i < b.ec; i++ {
		for _, e := range ecs {
			all = append(all, e[i])
		}
	}

	size := 4*version + 17
	best, bestPenalty := [][]bool(nil), -1
	for mask := 0; mask < 8; mask++ {
		q := &qrCode{size: size, modules: grid(size), function: grid(size)}
		q.functionPatterns(version)
		q.drawCodewords(all)
		q.applyMask(mask)
		q.formatBits(mask)
		if p := q.penalty(); bestPenalty < 0 || p < bestPenalty {
			best, bestPenalty = q.modules, p
		}
	}
	return best, nil
}

func grid(n int) [][]bool {
	g := make([][]bool, n)
	for i := range g {
		g[i] = make([]bool, n)
	}
	return g
}

func (q *qrCode) functionPatterns(version int) {
	n := q.size
	for i := 0; i < n; i++ {
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	finder := func(cx, cy int) {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := cx+dx, cy+dy
				if x < 0 || x >= n || y < 0 || y >= n {
					continue
				}
				d := max(abs(dx), abs(dy))
				q.set(x, y, d != 2 && d != 4)
			}
		}
	}
	finder(3, 3)
	finder(n-4, 3)
	finder(3, n-4)
	pos := qrAlign[version]
	for i, x := range pos {
		for j, y := range pos {
			last := len(pos) - 1
			if i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.set(x+dx, y+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	q.formatBits(0) // reserves the area; drawn again with the chosen mask
	if version >= 7 {
		rem := version
		for i := 0; i < 12; i++ {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := version<<12 | rem
		for i := 0; i < 18; i++ {
			dark := bits>>i&1 == 1
			a, b := n-11+i%3, i/3
			q.set(a, b, dark)
			q.set(b, a, dark)
		}
	}
}

// formatBits draws level M and the mask, both copies.
func (q *qrCode) formatBits(mask int) {
	n := q.size
	data := 0<<3 | mask // level M is 00
	rem := data
	for i := 0; i < 10; i++ {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 == 1 }
	for i := 0; i <= 5; i++ {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true)
}

func (q *qrCode) drawCodewords(data []byte) {
	n := q.size
	i := 0
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				y := vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if !q.function[y][x] && i < len(data)*8 {
					q.modules[y][x] = data[i>>3]>>(7-i&7)&1 == 1
					i++
				}
			}
		}
	}
}

func (q *qrCode) applyMask(mask int) {
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			if q.function[y][x] {
				continue
			}
			var flip bool
			switch mask {
			case 0:
				flip = (x+y)%2 == 0
			case 1:
				flip = y%2 == 0
			case 2:
				flip = x%3 == 0
			case 3:
				flip = (x+y)%3 == 0
			case 4:
				flip = (x/3+y/2)%2 == 0
			case 5:
				flip = x*y%2+x*y%3 == 0
			case 6:
				flip = (x*y%2+x*y%3)%2 == 0
			case 7:
				flip = ((x+y)%2+x*y%3)%2 == 0
			}
			if flip {
				q.modules[y][x] = !q.modules[y][x]
			}
		}
	}
}

// penalty scores runs, 2x2 blocks and the dark share; lower reads better.
func (q *qrCode) penalty() int {
	n, p, dark := q.size, 0, 0
	for y := 0; y < n; y++ {
		for _, horizontal := range []bool{true, false} {
			run, prev := 0, false
			for x := 0; x < n; x++ {
				m := q.modules[y][x]
				if !horizontal {
					m = q.modules[x][y]
				}
				if x > 0 && m == prev {
					run++
				} else {
					if run >= 5 {
						p += run - 2
					}
					run, prev = 1, m
				}
			}
			if run >= 5 {
				p += run - 2
			}
		}
		for x := 0; x < n; x++ {
			if q.modules[y][x] {
				dark++
			}
			if x < n-1 && y < n-1 {
				c := q.modules[y][x]
				if c == q.modules[y][x+1] && c == q.modules[y+1][x] && c == q.modules[y+1][x+1] {
					p += 3
				}
			}
		}
	}
	p += abs(dark*20-n*n*10) / (n * n) * 10
	return p
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func gfMul(x, y byte) byte {
	z := 0
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ (z>>7)*0x11D
		z ^= int(y>>i&1) * int(x)
	}
	return byte(z)
}

func rsDivisor(degree int) []byte {
	result := make([]byte, degree)
	result[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range result {
			result[j] = gfMul(result[j], root)
			if j+1 < len(result) {
				result[j] ^= result[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	return result
}

func rsRemainder(data, divisor []byte) []byte {
	result := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ result[0]
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i := range result {
			result[i] ^= gfMul(divisor[i], factor)
		}
	}
	return result
}

// qrSVG draws text as a QR code with a quiet zone.
func qrSVG(text string) (string, error) {
	m, err := qrMatrix(text)
	if err != nil {
		return "", err
	}
	n := len(m) + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y, row := range m {
		for x, dark := range row {
			if dark {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}
