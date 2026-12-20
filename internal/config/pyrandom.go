package config

import (
	"crypto/sha512"
	"encoding/binary"
	"math/bits"
)

// pyMT19937 matches CPython's random.Random(seed_bytes).shuffle for deterministic plan_sha256 parity.
type pyMT19937 struct {
	mt  [624]uint32
	mti int
}

func newPyMT19937FromBytes(seedBytes []byte) *pyMT19937 {
	h := sha512.Sum512(seedBytes)
	combined := append(append([]byte(nil), seedBytes...), h[:]...)
	wordCount := (len(combined) + 3) / 4
	padded := make([]byte, wordCount*4)
	copy(padded[len(padded)-len(combined):], combined)
	key := make([]uint32, wordCount)
	for i := range key {
		off := len(padded) - (i+1)*4
		key[i] = binary.BigEndian.Uint32(padded[off : off+4])
	}
	for len(key) > 1 && key[len(key)-1] == 0 {
		key = key[:len(key)-1]
	}
	m := &pyMT19937{}
	m.mt[0] = 19650218
	for m.mti = 1; m.mti < 624; m.mti++ {
		p := m.mt[m.mti-1]
		m.mt[m.mti] = 1812433253*(p^(p>>30)) + uint32(m.mti)
	}
	i, j := 1, 0
	for k := max(624, len(key)); k > 0; k-- {
		p := m.mt[i-1]
		m.mt[i] = (m.mt[i] ^ ((p ^ (p >> 30)) * 1664525)) + key[j] + uint32(j)
		if i++; i >= 624 {
			m.mt[0], i = m.mt[623], 1
		}
		if j++; j >= len(key) {
			j = 0
		}
	}
	for k := 623; k > 0; k-- {
		p := m.mt[i-1]
		m.mt[i] = (m.mt[i] ^ ((p ^ (p >> 30)) * 1566083941)) - uint32(i)
		if i++; i >= 624 {
			m.mt[0], i = m.mt[623], 1
		}
	}
	m.mt[0] = 0x80000000
	return m
}

func (m *pyMT19937) next() uint32 {
	if m.mti >= 624 {
		for kk := 0; kk < 624; kk++ {
			y := (m.mt[kk] & 0x80000000) | (m.mt[(kk+1)%624] & 0x7fffffff)
			m.mt[kk] = m.mt[(kk+397)%624] ^ (y >> 1) ^ ((y & 1) * 0x9908b0df)
		}
		m.mti = 0
	}
	y := m.mt[m.mti]
	m.mti++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	return y ^ (y >> 18)
}

func pySeededShuffle(seedBytes []byte, items []string) {
	if len(items) <= 1 {
		return
	}
	mt := newPyMT19937FromBytes(seedBytes)
	for i := len(items) - 1; i >= 1; i-- {
		k := bits.Len(uint(i + 1))
		for {
			if r := int(mt.next() >> uint(32-k)); r <= i {
				items[i], items[r] = items[r], items[i]
				break
			}
		}
	}
}
