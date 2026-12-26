// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"slices"
	"strconv"
)

// Reproduce the v1 stream exactly. Rejection sampling discards the incomplete
// final bucket before applying modulo, including for non-power-of-two sizes.
type pairedSampler struct {
	input  []byte
	block  [32]byte
	count  uint64
	offset int
}

func newPairedSampler(seed string) *pairedSampler {
	input := append([]byte("hgbench-paired-v1\x00"+seed), make([]byte, 8)...)
	return &pairedSampler{input: input, offset: 32}
}

func (s *pairedSampler) word() uint32 {
	if s.offset == 32 {
		binary.BigEndian.PutUint64(s.input[len(s.input)-8:], s.count)
		s.block = sha256.Sum256(s.input)
		s.offset = 0
		s.count++
	}
	w := binary.BigEndian.Uint32(s.block[s.offset:])
	s.offset += 4
	return w
}

func (s *pairedSampler) index(n int) int {
	cutoff := uint64(1<<32) / uint64(n) * uint64(n)
	for {
		w := s.word()
		if uint64(w) < cutoff {
			return int(w % uint32(n))
		}
	}
}

func pairedOrders(ids []string, seed string) map[string]string {
	sampler := newPairedSampler(seed)
	arms := make([]string, len(ids))
	for i := range ids {
		if i < (len(ids)+1)/2 {
			arms[i] = "AB"
		} else {
			arms[i] = "BA"
		}
	}
	for i := len(ids) - 1; i > 0; i-- {
		j := sampler.index(i + 1)
		arms[i], arms[j] = arms[j], arms[i]
	}
	result := make(map[string]string, len(ids))
	for i, id := range ids {
		result[id] = arms[i]
	}
	return result
}

func sortedPairMedian(values []float64) float64 {
	middle := len(values) / 2
	if len(values)%2 != 0 {
		return values[middle]
	}
	return values[middle-1]/2 + values[middle]/2
}
func pairMedian(values []float64) float64 {
	ordered := slices.Clone(values)
	slices.Sort(ordered)
	return sortedPairMedian(ordered)
}
func pairedRank(sorted []float64, q float64) float64 {
	return sorted[max(0, min(len(sorted)-1, int(math.Ceil(q*float64(len(sorted))))-1))]
}
func lagOneCorrelation(values []float64) *float64 {
	var center, num, den float64
	for _, x := range values {
		center += x / float64(len(values))
	}
	for i, a := range values {
		x := a - center
		den += float64(x * x)
		if i > 0 {
			num += float64(x * (values[i-1] - center))
		}
	}
	f := num / den
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	if f == 0 {
		f = 0
	}
	return &f
}

type pairReference struct {
	Finite bool     `json:"finite"`
	Low    *float64 `json:"low"`
	High   *float64 `json:"high"`
	K      int      `json:"k"`
	Bound  float64  `json:"iidMedianCoverageLowerBound"`
}

func pairedMedianReference(values []float64, tail float64) pairReference {
	n := len(values)
	mass, cumulative := math.Ldexp(1, -n), 0.0
	r := pairReference{Bound: 1}
	for j := 0; j < n/2; j++ {
		cumulative += mass
		if cumulative > tail {
			break
		}
		r.K = j + 1
		r.Bound = 1 - 2*cumulative
		mass *= float64(n-j) / float64(j+1)
	}
	if r.K > 0 {
		s := slices.Clone(values)
		slices.Sort(s)
		r.Finite, r.Low, r.High = true, &s[r.K-1], &s[n-r.K]
	}
	return r
}

type pairInterval struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}
type pairIntervals struct {
	Relative pairInterval `json:"relative"`
	Absolute pairInterval `json:"absolute"`
	SHA      string       `json:"bootstrapDistributionSha256"`
}

// Hash the sorted arrays in canonical JSON order. Stream numbers to avoid
// allocating a second full distribution at the million-replicate limit.
func distributionDigest(relative, absolute []float64) string {
	h := sha256.New()
	buf := make([]byte, 0, 32768)
	appendNumbers := func(values []float64) {
		for i, v := range values {
			if i > 0 {
				buf = append(buf, ',')
			}
			if v == 0 {
				buf = append(buf, '0')
			} else {
				format := byte('f')
				if a := math.Abs(v); a < 1e-6 || a >= 1e21 {
					format = 'e'
				}
				buf = strconv.AppendFloat(buf, v, format, -1, 64)
				if n := len(buf); format == 'e' && n >= 4 && buf[n-4] == 'e' && buf[n-3] == '-' && buf[n-2] == '0' {
					buf[n-2] = buf[n-1]
					buf = buf[:n-1]
				}
			}
			if len(buf) > 32000 {
				h.Write(buf)
				buf = buf[:0]
			}
		}
	}
	buf = append(buf, `{"absolute":[`...)
	appendNumbers(absolute)
	buf = append(buf, `],"relative":[`...)
	appendNumbers(relative)
	h.Write(append(buf, ']', '}'))
	return hex.EncodeToString(h.Sum(nil))
}
func bootstrapPairEffects(ctx context.Context, relative, absolute []float64, p *pairedPolicy, tail float64) (*pairIntervals, error) {
	n, count := len(relative), p.replicates
	r, a := make([]float64, count), make([]float64, count)
	rs, as := make([]float64, n), make([]float64, n)
	// Reset the stream per metric so the whole family uses the same draws.
	sampler := newPairedSampler(p.resampleSeed)
	for i := 0; i < count; i++ {
		if i%256 == 0 {
			if err := pairedDeadline(ctx); err != nil {
				return nil, err
			}
		}
		for j := 0; j < n; j++ {
			k := sampler.index(n)
			rs[j], as[j] = relative[k], absolute[k]
		}
		slices.Sort(rs)
		slices.Sort(as)
		r[i], a[i] = sortedPairMedian(rs), sortedPairMedian(as)
	}
	slices.Sort(r)
	slices.Sort(a)
	if err := pairedDeadline(ctx); err != nil {
		return nil, err
	}
	return &pairIntervals{pairInterval{pairedRank(r, tail), pairedRank(r, 1-tail)}, pairInterval{pairedRank(a, tail), pairedRank(a, 1-tail)}, distributionDigest(r, a)}, nil
}

func (c pairIntervals) relation(rel, abs float64) string {
	r, a := c.Relative, c.Absolute
	switch {
	case r.Low > rel && a.Low > abs:
		return "above-both-budgets"
	case r.High < -rel && a.High < -abs:
		return "below-both-budgets"
	case (r.Low >= -rel && r.High <= rel) || (a.Low >= -abs && a.High <= abs):
		return "within-at-least-one-budget"
	default:
		return "crosses-budget"
	}
}
